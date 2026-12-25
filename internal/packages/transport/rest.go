package transport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/actors/actor"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Inputs every transport.REST function accepts besides the ones its HTTPOperation maps.
const (
	RESTInputBaseURL = "baseUrl"
	RESTInputHeaders = "headers"
	RESTInputTimeout = "timeout"
)

const (
	defaultRESTTimeout = 30 * time.Second
	// maxRESTTimeout caps the timeout input, so a node cannot hold a connection open for hours.
	maxRESTTimeout = 5 * time.Minute
	// maxRESTResponseBytes bounds how much of a response body is kept in the workflow output.
	maxRESTResponseBytes = 10 << 20
	maxRESTRedirects     = 10
)

var (
	errNilHTTPOperation = errors.New("transport: rest function has no http operation")
	errNoBaseURL        = errors.New("no base URL: set the baseUrl input")
)

// RESTFunctionTransport runs a transport.REST function: it builds the request described by its
// workflow.HTTPOperation from the node input and calls the API directly, with no worker.
type RESTFunctionTransport struct {
	op     *workflow.HTTPOperation
	client *http.Client
	files  *files.Store
	tokens tokenCache
}

// NewRESTFunctionTransport creates the transport for one HTTP operation. store holds the files that
// uploads name by key; a nil one only allows inline content.
func NewRESTFunctionTransport(op *workflow.HTTPOperation, store *files.Store) FunctionTransport {
	return &RESTFunctionTransport{op: op, files: store, client: &http.Client{CheckRedirect: sameHostRedirect}}
}

// sameHostRedirect follows redirects only on the host of the first request: credentials can sit
// in custom headers (an apiKey scheme), which net/http would forward to any host.
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRESTRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRESTRedirects)
	}
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("redirect to another host (%s) is not followed", req.URL.Host)
	}
	return nil
}

// Execute calls the API. The call completes before it returns, so the handle is not needed.
func (t *RESTFunctionTransport) Execute(_ actor.Handle, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	return t.ExecuteSync(execInfo)
}

// ExecuteSync calls the API and returns its answer as {status, headers, body}. A non-2xx status
// is a FunctionError carrying the same data, so error edges and retries see the API's answer.
func (t *RESTFunctionTransport) ExecuteSync(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	if t.op == nil {
		return workflow.FunctionResult{}, errNilHTTPOperation
	}
	input := execInfo.Input
	if input == nil {
		input, _ = workflow.NewFunctionInputWith(map[string]any{})
	}

	ctx, cancel := context.WithTimeout(context.Background(), restTimeout(input))
	defer cancel()

	req, err := t.buildRequest(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	t.addStepKey(req, execInfo)
	resp, err := t.client.Do(req)
	if err != nil {
		return workflow.NewFunctionResultError(fmt.Errorf("%s %s: %w", t.op.Method, t.op.Path, withoutURL(err)))
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := readRESTResponse(resp)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		t.tokens.forget(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data["error"] = fmt.Sprintf("%s %s: HTTP %d", t.op.Method, t.op.Path, resp.StatusCode)
		return workflow.NewFunctionResult(workflow.FunctionError, data), nil
	}
	return workflow.NewFunctionResultSuccessWith(data), nil
}

func restTimeout(input *workflow.FunctionInput) time.Duration {
	secs := input.GetInt(RESTInputTimeout)
	if secs <= 0 {
		return defaultRESTTimeout
	}
	return min(time.Duration(secs)*time.Second, maxRESTTimeout)
}

var errInvalidURL = errors.New("the address is not a valid URL")

// withoutURL removes the URL from a client error. The path of the operation is enough to find it.
func withoutURL(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	if urlErr.Op == "parse" {
		return errInvalidURL // the parser quotes a part of the URL
	}
	return urlErr.Err
}

// addStepKey sends the key of the step in the header the API declares for it, or else in the usual one.
func (t *RESTFunctionTransport) addStepKey(req *http.Request, execInfo *workflow.ExecutionInfo) {
	name, ok := StepKeyHeader(execInfo, req.Method, func(name string) bool { return req.Header.Get(name) != "" })
	if !ok {
		return
	}
	for _, p := range t.op.Parameters {
		if name == IdempotencyHeader && p.In == workflow.HTTPInHeader && strings.HasSuffix(strings.ToLower(p.Name), "idempotency-key") {
			if req.Header.Get(p.Name) != "" {
				return
			}
			name = p.Name
		}
	}
	req.Header.Set(name, execInfo.StepKey)
}

func (t *RESTFunctionTransport) buildRequest(ctx context.Context, input *workflow.FunctionInput) (*http.Request, error) {
	op := t.op
	base := op.BaseURL
	if override := input.GetStr(RESTInputBaseURL); override != "" {
		base = override
	}
	if base == "" {
		return nil, errNoBaseURL
	}

	path := op.Path
	query := url.Values{}
	header := http.Header{}
	var cookies []*http.Cookie

	for _, p := range op.Parameters {
		value := input.Get(p.Input)
		if value == nil {
			if p.In == workflow.HTTPInPath {
				return nil, fmt.Errorf("missing path parameter %q (input %q)", p.Name, p.Input)
			}
			continue
		}
		switch p.In {
		case workflow.HTTPInPath:
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(stringValue(value)))
		case workflow.HTTPInQuery:
			addQueryValue(query, p, value)
		case workflow.HTTPInHeader:
			header.Set(p.Name, stringValue(value))
		case workflow.HTTPInCookie:
			cookies = append(cookies, &http.Cookie{Name: p.Name, Value: stringValue(value)}) //nolint:gosec // a request cookie has no attributes
		}
	}

	target, err := url.Parse(strings.TrimRight(base, "/") + path)
	if err != nil {
		return nil, withoutURL(err)
	}

	body, contentType, err := buildRESTBody(ctx, t.files, op.Body, input)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	header.Set("Accept", "application/json, */*;q=0.8")
	for k, v := range input.GetMapStr(RESTInputHeaders) {
		header.Set(k, v)
	}

	for _, a := range op.Auth {
		secret := input.GetStr(a.Input)
		if secret == "" {
			continue
		}
		switch a.Scheme {
		case workflow.HTTPAuthBearer:
			header.Set("Authorization", "Bearer "+secret)
		case workflow.HTTPAuthClientCredentials:
			if header.Get("Authorization") != "" {
				continue // the node also gives an access token
			}
			token, err := t.tokens.clientCredentialsToken(ctx, t.client, a, base, secret)
			if err != nil {
				return nil, err
			}
			header.Set("Authorization", "Bearer "+token)
		case workflow.HTTPAuthBasic:
			header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(secret)))
		case workflow.HTTPAuthAPIKey:
			switch a.In {
			case workflow.HTTPInQuery:
				query.Set(a.Name, secret)
			case workflow.HTTPInCookie:
				cookies = append(cookies, &http.Cookie{Name: a.Name, Value: secret}) //nolint:gosec // a request cookie has no attributes
			default:
				header.Set(a.Name, secret)
			}
		}
	}

	if len(query) > 0 {
		existing := target.Query()
		for k, vs := range query {
			for _, v := range vs {
				existing.Add(k, v)
			}
		}
		target.RawQuery = existing.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(op.Method), target.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header = header
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req, nil
}

func addQueryValue(query url.Values, p workflow.HTTPParameter, value any) {
	items, isList := value.([]any)
	if !isList {
		query.Add(p.Name, stringValue(value))
		return
	}
	if !p.Explode {
		parts := make([]string, len(items))
		for i, item := range items {
			parts[i] = stringValue(item)
		}
		query.Add(p.Name, strings.Join(parts, ","))
		return
	}
	for _, item := range items {
		query.Add(p.Name, stringValue(item))
	}
}

func buildRESTBody(ctx context.Context, store *files.Store, spec *workflow.HTTPRequestBody, input *workflow.FunctionInput) (io.Reader, string, error) {
	if spec == nil {
		return nil, "", nil
	}
	mediaType, _, _ := mime.ParseMediaType(spec.ContentType)
	if mediaType == multipartFormData {
		return buildMultipartBody(ctx, store, spec, input)
	}
	if spec.File {
		return buildFileBody(ctx, store, spec, input)
	}

	var payload any
	if spec.Input != "" {
		payload = revealSecrets(input.Get(spec.Input))
	} else {
		fields := make(map[string]any, len(spec.Fields))
		for _, f := range spec.Fields {
			if v := input.Get(f.Input); v != nil {
				fields[f.Name] = revealSecrets(v)
			}
		}
		if len(fields) > 0 {
			payload = fields
		}
	}
	if payload == nil {
		return nil, "", nil
	}

	switch {
	case isJSONMediaType(mediaType):
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, "", fmt.Errorf("encode request body: %w", err)
		}
		return bytes.NewReader(raw), spec.ContentType, nil
	case mediaType == "application/x-www-form-urlencoded":
		obj, ok := payload.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("form body must be an object, got %T", payload)
		}
		form := url.Values{}
		for k, v := range obj {
			form.Set(k, stringValue(v))
		}
		return strings.NewReader(form.Encode()), spec.ContentType, nil
	default:
		return strings.NewReader(stringValue(payload)), spec.ContentType, nil
	}
}

func readRESTResponse(resp *http.Response) (map[string]any, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRESTResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	truncated := len(raw) > maxRESTResponseBytes
	if truncated {
		raw = raw[:maxRESTResponseBytes]
	}

	headers := make(map[string]any, len(resp.Header))
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}

	var body any = string(raw)
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if isJSONMediaType(mediaType) && len(raw) > 0 && !truncated {
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			body = decoded
		}
	}

	data := map[string]any{
		"status":  resp.StatusCode,
		"headers": headers,
		"body":    body,
	}
	if truncated {
		data["truncated"] = true
	}
	return data, nil
}

func isJSONMediaType(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// stringValue renders a scalar input for a URL, header or form field. Resolved secrets are
// revealed here, at the edge where the request leaves the engine.
func stringValue(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case secrets.SecretValue:
		return val.Reveal()
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case map[string]any, []any:
		raw, err := json.Marshal(revealSecrets(val))
		if err != nil {
			return fmt.Sprint(val)
		}
		return string(raw)
	default:
		return fmt.Sprint(val)
	}
}

// revealSecrets returns v with every resolved secret replaced by its plaintext, so a credential
// placed inside a request body reaches the API instead of the redaction marker.
func revealSecrets(v any) any {
	switch val := v.(type) {
	case secrets.SecretValue:
		return val.Reveal()
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = revealSecrets(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = revealSecrets(item)
		}
		return out
	default:
		return v
	}
}

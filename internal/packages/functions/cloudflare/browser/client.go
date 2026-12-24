package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultEndpoint = "https://api.cloudflare.com/client/v4"
	maxErrorChars   = 1000
	closeTimeout    = 10 * time.Second
	// sessionHeader names the browser a script ran in, which stays open after the call.
	sessionHeader = "cf-browser-session-id"
)

var (
	// ErrCredentialsRequired is returned when a node has no account id or API token
	ErrCredentialsRequired = errors.New("accountId and apiToken are required: map them from a credential")
	// ErrBadID is returned for an account or job id with characters no id has
	ErrBadID = errors.New("is not a valid id")
	// ErrCloudflare is wrapped by every error Cloudflare answers with
	ErrCloudflare = errors.New("cloudflare browser run")
	// ErrBadAnswer is returned when the answer is not in the documented form
	ErrBadAnswer = errors.New("unexpected answer")

	idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// call is one function run with its account and token
type call struct {
	ctx      context.Context
	http     *http.Client
	base     string
	token    string
	input    *workflow.FunctionInput
	files    *files.Store
	maxBytes int64
}

// answer is a successful response
type answer struct {
	body        []byte
	contentType string
}

type operation func(c *call) (map[string]any, error)

func (p *browserPkg) run(op operation) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		ctx, cancel := context.WithTimeout(execInfo.Context(), p.opts.Timeout)
		defer cancel()
		c, err := p.open(ctx, execInfo.Input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		out, err := op(c)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
}

func (p *browserPkg) open(ctx context.Context, input *workflow.FunctionInput) (*call, error) {
	account, token := strings.TrimSpace(input.GetStr("accountId")), strings.TrimSpace(input.GetStr("apiToken"))
	if account == "" || token == "" {
		return nil, ErrCredentialsRequired
	}
	if !idPattern.MatchString(account) {
		return nil, fmt.Errorf("accountId %w", ErrBadID)
	}
	return &call{
		ctx:      ctx,
		http:     p.http,
		base:     p.opts.Endpoint + "/accounts/" + account + "/browser-rendering/",
		token:    token,
		input:    input,
		files:    p.files,
		maxBytes: p.files.MaxSize(),
	}, nil
}

// post sends body as JSON. A browser that the call leaves open is closed.
func (c *call) post(path string, query url.Values, body map[string]any) (*answer, error) {
	data, err := json.Marshal(reveal(body))
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return c.send(http.MethodPost, path, query, data)
}

func (c *call) send(method, path string, query url.Values, body []byte) (*answer, error) {
	address := c.base + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(c.ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	defer func() { _ = res.Body.Close() }()
	if id := res.Header.Get(sessionHeader); id != "" {
		defer c.closeSession(id)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, c.maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read answer: %w", ErrCloudflare, err)
	}
	if int64(len(data)) > c.maxBytes {
		return nil, fmt.Errorf("%w: the answer is over %d bytes", files.ErrTooLarge, c.maxBytes)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, c.failure(res.StatusCode, data)
	}
	contentType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	return &answer{body: data, contentType: contentType}, nil
}

// closeSession ends a browser that Cloudflare would otherwise keep open, and charge for, until it
// is idle for long enough. A failure is ignored: the idle limit ends the browser anyway.
func (c *call) closeSession(id string) {
	if !idPattern.MatchString(id) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), closeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.base+"devtools/browser/"+id, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if res, err := c.http.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

// envelope is the form of every JSON answer of the Cloudflare API
type envelope struct {
	Success *bool           `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	} `json:"errors"`
}

// failure turns an error answer into an error with Cloudflare's own codes and messages.
func (c *call) failure(status int, body []byte) error {
	var env envelope
	var parts []string
	if json.Unmarshal(body, &env) == nil {
		for _, e := range env.Errors {
			text := e.Message
			if e.Detail != "" {
				text += ": " + e.Detail
			}
			parts = append(parts, fmt.Sprintf("%s (code %d)", text, e.Code))
		}
	}
	text := strings.ReplaceAll(strings.Join(parts, "; "), c.token, "[token]")
	if text == "" {
		text = http.StatusText(status)
	}
	if runes := []rune(text); len(runes) > maxErrorChars {
		text = string(runes[:maxErrorChars]) + "..."
	}
	return fmt.Errorf("%w: status %d: %s", ErrCloudflare, status, text)
}

// result reads the result of a JSON answer.
func (c *call) result(a *answer) (any, error) {
	var env envelope
	if err := json.Unmarshal(a.body, &env); err != nil {
		return nil, fmt.Errorf("%w: %w: not JSON (%s)", ErrCloudflare, ErrBadAnswer, a.contentType)
	}
	if env.Success != nil && !*env.Success {
		return nil, c.failure(http.StatusOK, a.body)
	}
	if len(env.Result) == 0 {
		return nil, nil
	}
	var value any
	if err := json.Unmarshal(env.Result, &value); err != nil {
		return nil, fmt.Errorf("%w: %w: %w", ErrCloudflare, ErrBadAnswer, err)
	}
	return value, nil
}

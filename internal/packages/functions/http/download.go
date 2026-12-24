package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// DownloadFunctionID is the id of the download function
const DownloadFunctionID = "download"

const (
	defaultDownloadTimeout = 60 * time.Second
	maxDownloadTimeout     = 10 * time.Minute
	maxDownloadRedirects   = 10
)

var (
	// ErrInvalidDownloadURL is returned when url is not an absolute http or https URL
	ErrInvalidDownloadURL = errors.New("url must be an absolute http or https URL")
	// ErrTooManyRedirects is returned when a download is redirected over and over
	ErrTooManyRedirects = errors.New("too many redirects")
)

// DownloadFunctionMetadata returns the metadata for the download function
func DownloadFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "url", Type: "string", Required: true, Description: "The http or https URL to download"},
				{Name: "file", Type: "string", Required: true, Description: "File key to save to, for example imports/report.pdf. An existing file is replaced"},
				{Name: "headers", Type: "map", Description: "Request headers. After a redirect to another host only Accept, Accept-Language and User-Agent are sent"},
				{Name: "timeout", Type: "int", Description: "Seconds for the whole download, up to 600", Default: int(defaultDownloadTimeout / time.Second)},
				{Name: "maxBytes", Type: "int", Description: "Fail when the file is larger than this. Default and maximum: the limit of file keys (FILES_MAX_SIZE_MB)"},
				{Name: "loginUrl", Type: "string", Description: "Where the site's login form is sent. When set, the node signs in first and downloads with the session"},
				{Name: "loginUser", Type: "string", Description: "User name or e-mail. Use a {{secret:NAME}} reference"},
				{Name: "loginPassword", Type: "string", Description: "Password. Use a {{secret:NAME}} reference"},
				{Name: "loginUserField", Type: "string", Description: "Name of the user field in the form", Default: defaultLoginUserField},
				{Name: "loginPasswordField", Type: "string", Description: "Name of the password field in the form", Default: defaultLoginPasswordField},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "file", Type: "string", Description: "The file key"},
				{Name: "size", Type: "int", Description: "Size in bytes"},
				{Name: "sha256", Type: "string", Description: "SHA-256 of the file in hexadecimal, to tell if it was already downloaded"},
				{Name: "contentType", Type: "string", Description: "Content-Type sent by the server"},
				{Name: "status", Type: "int", Description: "The HTTP status"},
			},
		},
	}
}

func makeDownloadFunction(store *files.Store) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		key, err := files.CleanKey(input.GetStr("file"))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		target, err := absoluteURL(input.GetStr("url"))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}

		ctx, cancel := context.WithTimeout(execInfo.Context(), downloadTimeout(input))
		defer cancel()
		headers := input.GetMapStr("headers")
		session, err := signIn(ctx, input, target, headers["User-Agent"])
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		got, err := fetch(ctx, session, target.String(), headers, downloadLimit(input, store.MaxSize()))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		if _, err := store.Put(ctx, key, got.body); err != nil {
			return workflow.NewFunctionResultError(err)
		}
		sum := sha256.Sum256(got.body)
		return workflow.NewFunctionResult(workflow.FunctionSuccess, map[string]any{
			"file":        key,
			"size":        len(got.body),
			"sha256":      hex.EncodeToString(sum[:]),
			"contentType": got.contentType,
			"status":      got.status,
		}), nil
	}
}

func downloadTimeout(input *workflow.FunctionInput) time.Duration {
	timeout := time.Duration(input.GetInt("timeout")) * time.Second
	if timeout <= 0 {
		return defaultDownloadTimeout
	}
	return min(timeout, maxDownloadTimeout)
}

func downloadLimit(input *workflow.FunctionInput, maxSize int64) int64 {
	limit := int64(input.GetInt("maxBytes"))
	if limit <= 0 {
		return maxSize
	}
	return min(limit, maxSize)
}

type downloaded struct {
	body        []byte
	contentType string
	status      int
}

func absoluteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ErrInvalidDownloadURL
	}
	return u, nil
}

// fetch downloads target. session holds the cookies of a login, or is nil.
func fetch(ctx context.Context, session http.CookieJar, target string, headers map[string]string, limit int64) (*downloaded, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return nil, ErrInvalidDownloadURL
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	client := &http.Client{CheckRedirect: dropHeadersForOtherHosts, Jar: session}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: %w", withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("download: the server answered %s", resp.Status)
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", files.ErrTooLarge, resp.ContentLength, limit)
	}
	// A large body is read into a buffer of its size: growing one takes several times the memory.
	var body bytes.Buffer
	if resp.ContentLength > 0 {
		body.Grow(int(resp.ContentLength) + bytes.MinRead)
	}
	// One byte over the limit is enough to tell a file that does not fit from one that does.
	if _, err := body.ReadFrom(io.LimitReader(resp.Body, limit+1)); err != nil {
		return nil, fmt.Errorf("download: %w", err)
	}
	if int64(body.Len()) > limit {
		return nil, fmt.Errorf("%w: over %d bytes", files.ErrTooLarge, limit)
	}
	return &downloaded{body: body.Bytes(), contentType: resp.Header.Get("Content-Type"), status: resp.StatusCode}, nil
}

// dropHeadersForOtherHosts keeps the caller's headers away from a host it did not name. net/http
// already drops Authorization and Cookie, but not keys sent in headers such as X-Api-Key.
func dropHeadersForOtherHosts(req *http.Request, via []*http.Request) error {
	if len(via) >= maxDownloadRedirects {
		return ErrTooManyRedirects
	}
	if req.URL.Host == via[0].URL.Host && req.URL.Scheme == via[0].URL.Scheme {
		return nil
	}
	kept := http.Header{}
	for _, name := range []string{"Accept", "Accept-Language", "User-Agent"} {
		if values := req.Header.Values(name); len(values) > 0 {
			kept[name] = values
		}
	}
	req.Header = kept //nolint:gosec // only the three harmless headers above are kept
	return nil
}

// withoutURL removes the URL from a client error, since a signed URL carries its credential.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/net/html/charset"
)

// DownloadFunctionID is the id of the download function
const DownloadFunctionID = "download"

const (
	defaultDownloadTimeout = 60 * time.Second
	maxDownloadTimeout     = 10 * time.Minute
	maxDownloadRedirects   = 10
	// defaultTextLimit keeps a page returned as text small: it is stored with the execution.
	defaultTextLimit = 1 << 20
	maxTextLimit     = 10 << 20
)

var (
	// ErrInvalidDownloadURL is returned when url is not an absolute http or https URL
	ErrInvalidDownloadURL = errors.New("url must be an absolute http or https URL")
	// ErrDownloadTarget is returned when it is not clear if the body goes to a file or to the output
	ErrDownloadTarget = errors.New("set file to save the download, or asText to get it as text, not both")
	// ErrNotText is returned when a body asked for as text is a binary file
	ErrNotText = errors.New("the body is not text")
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
				{Name: "file", Type: "string", Description: "File key to save to, for example imports/report.pdf. An existing file is replaced. Required unless asText is set"},
				{Name: "asText", Type: "bool", Description: "Return the body in the output text and save no file. For a web page the next node reads", Default: false},
				{Name: "headers", Type: "map", Description: "Request headers. After a redirect to another host only Accept, Accept-Language and User-Agent are sent"},
				{Name: "timeout", Type: "int", Description: "Seconds for the whole download, up to 600", Default: int(defaultDownloadTimeout / time.Second)},
				{Name: "maxBytes", Type: "int", Description: "Fail when the file is larger than this. Default: FILES_MAX_SIZE_MB, the most that nodes reading a whole file take. Maximum: FILES_MAX_STREAM_SIZE_MB. With asText: default 1 MiB, maximum 10 MiB"},
				{Name: "loginUrl", Type: "string", Description: "Where the site's login form is sent. When set, the node signs in first and downloads with the session"},
				{Name: "loginUser", Type: "string", Description: "User name or e-mail. Use a {{secret:NAME}} reference"},
				{Name: "loginPassword", Type: "string", Description: "Password. Use a {{secret:NAME}} reference"},
				{Name: "loginUserField", Type: "string", Description: "Name of the user field in the form", Default: defaultLoginUserField},
				{Name: "loginPasswordField", Type: "string", Description: "Name of the password field in the form", Default: defaultLoginPasswordField},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "file", Type: "string", Description: "The file key. Empty with asText"},
				{Name: "text", Type: "string", Description: "The body in UTF-8, only with asText"},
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
		asText, _ := input.Get("asText").(bool)
		key, err := downloadKey(input.GetStr("file"), asText)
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
		limit := downloadLimit(input, store, asText)
		resp, err := fetch(ctx, session, target.String(), headers, limit)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body := &measuredBody{r: resp.Body, limit: limit, hash: sha256.New()}
		output := map[string]any{"contentType": resp.Header.Get("Content-Type"), "status": resp.StatusCode}
		if asText {
			output["text"], err = readText(body, resp.Header.Get("Content-Type"))
		} else {
			output["file"], err = store.PutStream(ctx, key, body)
		}
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		output["size"], output["sha256"] = int(body.size), hex.EncodeToString(body.hash.Sum(nil))
		return workflow.NewFunctionResult(workflow.FunctionSuccess, output), nil
	}
}

// measuredBody counts and hashes a body while it is read, and fails when it passes the limit.
type measuredBody struct {
	r     io.Reader
	limit int64
	size  int64
	hash  hash.Hash
}

func (b *measuredBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.size += int64(n)
	_, _ = b.hash.Write(p[:n])
	if b.size > b.limit {
		return n, fmt.Errorf("%w: over %d bytes", files.ErrTooLarge, b.limit)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("download: %w", err)
	}
	return n, err
}

func readText(body io.Reader, contentType string) (string, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return "", err
	}
	return decodeText(data, contentType)
}

// downloadKey returns the key to save to, or an empty one when the body is returned as text.
func downloadKey(file string, asText bool) (string, error) {
	if asText != (file == "") {
		return "", ErrDownloadTarget
	}
	if asText {
		return "", nil
	}
	return files.CleanKey(file)
}

// decodeText converts a page to UTF-8, from the charset the server or the page declares.
func decodeText(body []byte, contentType string) (string, error) {
	if bytes.IndexByte(body, 0) >= 0 {
		return "", ErrNotText
	}
	if utf8.Valid(body) {
		return string(body), nil
	}
	reader, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return "", fmt.Errorf("read the body as text: %w", err)
	}
	text, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("read the body as text: %w", err)
	}
	return string(text), nil
}

func downloadTimeout(input *workflow.FunctionInput) time.Duration {
	timeout := time.Duration(input.GetInt("timeout")) * time.Second
	if timeout <= 0 {
		return defaultDownloadTimeout
	}
	return min(timeout, maxDownloadTimeout)
}

// downloadLimit returns the largest body accepted. A file goes to the store in parts, so maxBytes can
// ask for more than the nodes that hold a whole file take.
func downloadLimit(input *workflow.FunctionInput, store *files.Store, asText bool) int64 {
	fallback, most := store.MaxSize(), store.MaxStreamSize()
	if asText {
		fallback, most = min(defaultTextLimit, store.MaxSize()), min(maxTextLimit, store.MaxSize())
	}
	limit := int64(input.GetInt("maxBytes"))
	if limit <= 0 {
		return fallback
	}
	return min(limit, most)
}

func absoluteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ErrInvalidDownloadURL
	}
	return u, nil
}

// fetch asks for target. The caller closes the body. session holds the cookies of a login, or is nil.
func fetch(ctx context.Context, session http.CookieJar, target string, headers map[string]string, limit int64) (*http.Response, error) {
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
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download: the server answered %s", resp.Status)
	}
	if resp.ContentLength > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: %d bytes, limit %d", files.ErrTooLarge, resp.ContentLength, limit)
	}
	return resp, nil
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

var errInvalidURL = errors.New("the address is not a valid URL")

// withoutURL removes the URL from a client error, since a signed URL carries its credential.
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

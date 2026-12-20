package whatsapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
)

// DefaultAPIBase is the Graph API endpoint
const DefaultAPIBase = "https://graph.facebook.com"

// DefaultAPIVersion is the Graph API version used when a node does not set apiVersion
const DefaultAPIVersion = "v26.0"

// Graph API error codes with a specific meaning for workflows
const (
	codeOutsideWindow = 131047 // more than 24 hours since the customer's last message
	codeRateLimit     = 130429 // throughput reached
	codeSpamRateLimit = 131048
	codePairRateLimit = 131056 // too many messages to the same user
)

// APIError is an error answer from the Graph API
type APIError struct {
	Status  int
	Code    int
	Subcode int
	Message string
	Details string
	TraceID string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("whatsapp: %d %s", e.Code, e.Message)
	if e.Code == 0 {
		msg = fmt.Sprintf("whatsapp: HTTP %d %s", e.Status, e.Message)
	}
	if e.Details != "" {
		msg += ": " + e.Details
	}
	if e.Code == codeOutsideWindow {
		msg += " (outside the 24 hour customer service window: send a template message)"
	}
	return msg
}

// RateLimited reports whether the call can be retried later
func (e *APIError) RateLimited() bool {
	switch e.Code {
	case codeRateLimit, codeSpamRateLimit, codePairRateLimit, 4, 80007:
		return true
	}
	return e.Status == http.StatusTooManyRequests
}

type client struct {
	base string
	http *http.Client
}

// apiVersionPattern is the form of a Graph API version, such as v21.0
var apiVersionPattern = regexp.MustCompile(`^v\d{1,3}\.\d{1,3}$`)

// ErrAPIVersion is returned when apiVersion is not like v21.0
var ErrAPIVersion = errors.New("apiVersion must look like v21.0")

// idPattern is what Graph API ids look like (digits for phone numbers and accounts, letters
// and digits for media). Anything else could change the request path.
var idPattern = regexp.MustCompile(`^[0-9A-Za-z_-]+$`)

// ErrRedirect is returned when the Graph API or a media host answers with a redirect
var ErrRedirect = errors.New("whatsapp: redirects are not followed")

// checkID validates an id that goes into a URL path.
func checkID(name, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%s must contain only letters, digits, _ and -", name)
	}
	return nil
}

// checkVersion validates an apiVersion input. Empty means DefaultAPIVersion.
func checkVersion(version string) error {
	if version != "" && !apiVersionPattern.MatchString(version) {
		return ErrAPIVersion
	}
	return nil
}

// endpoint builds a Graph API URL. Each part is path escaped, so an id from input cannot add
// path segments or a query string.
func (c *client) endpoint(version string, parts ...string) string {
	if version == "" {
		version = DefaultAPIVersion
	}
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = url.PathEscape(part)
	}
	return strings.TrimRight(c.base, "/") + "/" + version + "/" + strings.Join(escaped, "/")
}

// do sends a request with the bearer token and decodes the JSON answer into out.
func (c *client) do(ctx context.Context, token, method, rawURL, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return fmt.Errorf("whatsapp: build request: %w", redactURLError(err))
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("whatsapp: request failed: %w", redactURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("whatsapp: read response: %w", err)
	}
	if resp.StatusCode >= 300 {
		return decodeError(resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("whatsapp: invalid response (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func decodeError(status int, raw []byte) error {
	var envelope struct {
		Error struct {
			Message   string `json:"message"`
			Code      int    `json:"code"`
			Subcode   int    `json:"error_subcode"`
			FBTraceID string `json:"fbtrace_id"`
			ErrorData struct {
				Details string `json:"details"`
			} `json:"error_data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error.Message == "" {
		return &APIError{Status: status, Message: http.StatusText(status)}
	}
	e := envelope.Error
	return &APIError{Status: status, Code: e.Code, Subcode: e.Subcode, Message: e.Message, Details: e.ErrorData.Details, TraceID: e.FBTraceID}
}

func (c *client) postJSON(ctx context.Context, token, rawURL string, payload, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.do(ctx, token, http.MethodPost, rawURL, "application/json", bytes.NewReader(raw), out)
}

func (c *client) get(ctx context.Context, token, rawURL string, query url.Values, out any) error {
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	return c.do(ctx, token, http.MethodGet, rawURL, "", nil, out)
}

// upload sends a file to POST /{phone-number-id}/media and returns the media id.
func (c *client) upload(ctx context.Context, token, rawURL, name, mimeType string, data []byte) (string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("messaging_product", "whatsapp")
	_ = w.WriteField("type", mimeType)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	header.Set("Content-Type", mimeType)
	part, err := w.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, token, http.MethodPost, rawURL, w.FormDataContentType(), &buf, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("whatsapp: media upload returned no id")
	}
	return out.ID, nil
}

// mediaHostSuffixes are the hosts Meta serves media from. The bearer token is only sent there
// (or to the configured API host), never to a URL some other answer pointed at.
var mediaHostSuffixes = []string{"fbsbx.com", "facebook.com", "whatsapp.net"}

// ErrMediaHost is returned when a media URL points outside Meta's hosts
var ErrMediaHost = errors.New("whatsapp: media url is not on a Meta host")

func (c *client) checkMediaHost(u *url.URL) error {
	host := strings.ToLower(u.Hostname())
	if base, err := url.Parse(c.base); err == nil && strings.EqualFold(base.Host, u.Host) {
		return nil
	}
	if u.Scheme != "https" {
		return ErrMediaHost
	}
	for _, suffix := range mediaHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return nil
		}
	}
	return ErrMediaHost
}

// redactURLError drops the query string from a transport error. The OAuth calls carry
// client_secret, code and the app access token in the query, and *url.Error prints the full URL.
func redactURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	where := "request"
	if u, parseErr := url.Parse(ue.URL); parseErr == nil {
		where = u.Scheme + "://" + u.Host + u.Path
	}
	return fmt.Errorf("%s %s: %w", ue.Op, where, ue.Err)
}

// fetch downloads a media URL (it needs the same bearer token).
func (c *client) fetch(ctx context.Context, token, rawURL string, maxBytes int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	if err := c.checkMediaHost(req.URL); err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("whatsapp: download failed: %w", redactURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("whatsapp: download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("whatsapp: media is larger than %d bytes", maxBytes)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

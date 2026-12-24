package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
)

const (
	apiBase        = "https://api.cloudflare.com/client/v4"
	jsonType       = "application/json"
	defaultType    = "application/octet-stream"
	maxJSON        = 10 << 20
	maxErrorDetail = 500
)

// ErrResponseTooLarge is returned when Cloudflare answers with more than the limit of the call
var ErrResponseTooLarge = errors.New("cloudflare: the response is too large")

// APIError is a failed call. It never holds the token.
type APIError struct {
	// Status is the HTTP status, 200 for a call that failed inside a successful answer
	Status int
	// Code is Cloudflare's error code, zero when there is none
	Code    int
	Message string
}

func (e *APIError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("cloudflare: HTTP %d: %d %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("cloudflare: HTTP %d: %s", e.Status, e.Message)
}

// request is one HTTP call. Its time limit comes from the context.
type request struct {
	method string
	// url is the full address without the query. Each caller builds it on a fixed host.
	url         string
	query       url.Values
	body        []byte
	contentType string
	// token is sent as a bearer token when set
	token string
	// limit caps the response body in bytes. Zero means maxJSON.
	limit int64
}

type response struct {
	status      int
	contentType string
	body        []byte
}

// send makes the call and returns the raw response, or an *APIError for a status of 400 or more.
func send(ctx context.Context, client *http.Client, r request) (*response, error) {
	address := r.url
	if len(r.query) > 0 {
		address += "?" + r.query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, address, bytes.NewReader(r.body))
	if err != nil {
		return nil, fmt.Errorf("cloudflare: %w", err)
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	limit := r.limit
	if limit <= 0 {
		limit = maxJSON
	}
	if resp.StatusCode >= http.StatusBadRequest {
		// The size limit of the call is about the data asked for, not about an error.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, newAPIError(resp.StatusCode, body)
	}
	body, err := cloud.ReadLimited(resp.Body, resp.ContentLength, limit)
	if errors.Is(err, cloud.ErrObjectTooLarge) {
		return nil, fmt.Errorf("%w (limit %d bytes)", ErrResponseTooLarge, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("cloudflare: read response: %w", err)
	}
	return &response{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: body}, nil
}

// decode parses a JSON answer and turns "success": false into an *APIError.
func (r *response) decode() (any, error) {
	if len(bytes.TrimSpace(r.body)) == 0 {
		return map[string]any{}, nil
	}
	var out any
	if err := json.Unmarshal(r.body, &out); err != nil {
		return nil, fmt.Errorf("cloudflare: the response (HTTP %d) is not JSON", r.status)
	}
	if object, ok := out.(map[string]any); ok && object["success"] == false {
		return nil, newAPIError(r.status, r.body)
	}
	return out, nil
}

func (r *response) isJSON() bool {
	mediaType, _, _ := strings.Cut(r.contentType, ";")
	return strings.TrimSpace(mediaType) == jsonType
}

// newAPIError reads the error shapes Cloudflare's services use: a list of errors, one error
// object, or text.
func newAPIError(status int, body []byte) *APIError {
	type detail struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	e := &APIError{Status: status}
	var list struct {
		Errors []detail `json:"errors"`
	}
	var single struct {
		Error detail `json:"error"`
	}
	var text struct {
		Error string `json:"error"`
	}
	switch {
	case json.Unmarshal(body, &list) == nil && len(list.Errors) > 0:
		e.Code, e.Message = list.Errors[0].Code, list.Errors[0].Message
	case json.Unmarshal(body, &single) == nil && single.Error.Message != "":
		e.Code, e.Message = single.Error.Code, single.Error.Message
	case json.Unmarshal(body, &text) == nil && text.Error != "":
		e.Message = text.Error
	default:
		e.Message = strings.TrimSpace(strings.ToValidUTF8(string(body), ""))
	}
	if len(e.Message) > maxErrorDetail {
		e.Message = strings.ToValidUTF8(e.Message[:maxErrorDetail], "")
	}
	if e.Message == "" {
		e.Message = http.StatusText(status)
	}
	return e
}

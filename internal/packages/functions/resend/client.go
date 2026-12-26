package resend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
)

const (
	apiBase        = "https://api.resend.com"
	jsonType       = "application/json"
	maxResponse    = 10 << 20
	maxErrorDetail = 500
	// maxRateTries is how many times a call is made while Resend answers that calls come too fast
	maxRateTries   = 6
	rateLimited    = "rate_limit_exceeded"
	defaultRateGap = time.Second
	maxRateGap     = 10 * time.Second
)

// APIError is a failed call. It never holds the API key.
type APIError struct {
	Status int
	// Name is Resend's name for the error, such as validation_error
	Name    string
	Message string
}

func (e *APIError) Error() string {
	if e.Name != "" {
		return fmt.Sprintf("resend: HTTP %d: %s: %s", e.Status, e.Name, e.Message)
	}
	return fmt.Sprintf("resend: HTTP %d: %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var failed *APIError
	return errors.As(err, &failed) && failed.Status == http.StatusNotFound
}

// request is one HTTP call
type request struct {
	method, path string
	query        url.Values
	body         []byte
	contentType  string
	apiKey       string
	// key makes Resend do the work of a repeated call only once
	key string
}

type client struct {
	http *http.Client
}

// send makes the call and returns the JSON answer. Resend allows a few calls per second for a whole
// team, so a call that comes too fast waits as long as Resend says and is made again.
func (c *client) send(ctx context.Context, r request) (any, error) {
	for try := 1; ; try++ {
		answer, wait, err := c.once(ctx, r)
		var failed *APIError
		if !errors.As(err, &failed) || failed.Name != rateLimited || try == maxRateTries {
			return answer, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
	}
}

func (c *client) once(ctx context.Context, r request) (any, time.Duration, error) {
	address := apiBase + r.path
	if len(r.query) > 0 {
		address += "?" + r.query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, address, bytes.NewReader(r.body))
	if err != nil {
		return nil, 0, fmt.Errorf("resend: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	// Resend refuses a call without a user agent.
	req.Header.Set("User-Agent", "fuse")
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	if r.key != "" {
		req.Header.Set(transport.IdempotencyHeader, r.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("resend: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, retryAfter(resp.Header), newAPIError(resp.StatusCode, body)
	}
	body, err := cloud.ReadLimited(resp.Body, resp.ContentLength, maxResponse)
	if err != nil {
		return nil, 0, fmt.Errorf("resend: read response: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return map[string]any{}, 0, nil
	}
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, 0, fmt.Errorf("resend: the response (HTTP %d) is not JSON", resp.StatusCode)
	}
	return answer, 0, nil
}

func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.ParseFloat(header.Get("Retry-After"), 64)
	if err != nil || seconds < 0 {
		return defaultRateGap
	}
	return time.Duration(min(seconds, maxRateGap.Seconds()) * float64(time.Second))
}

func newAPIError(status int, body []byte) *APIError {
	e := &APIError{Status: status}
	var detail struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &detail) == nil && detail.Message != "" {
		e.Name, e.Message = detail.Name, detail.Message
	} else {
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

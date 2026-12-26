package elevenlabs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxErrorText  = 500
	maxTries      = 6
	maxRetryAfter = time.Minute
	// dailyLimit is a refusal that waiting some seconds does not change
	dailyLimit = "daily_generation_limit_reached"
)

var (
	errKey     = errors.New("apiKey is required")
	errTimeout = errors.New("elevenlabs did not finish in time")
)

// apiError is an answer that is not a success. It never holds the key.
type apiError struct {
	status        int
	code, message string
	retryAfter    time.Duration
}

func (e *apiError) Error() string {
	if e.code == "" {
		return fmt.Sprintf("elevenlabs answered %d: %s", e.status, e.message)
	}
	return fmt.Sprintf("elevenlabs answered %d: %s (%s)", e.status, e.message, e.code)
}

// temporary tells if the same request may work in a moment. Nothing was made or charged then.
func (e *apiError) temporary() bool {
	return e.status == http.StatusTooManyRequests && e.code != dailyLimit || e.status >= 500
}

// client makes calls with the key of one node.
type client struct {
	*elevenLabsPkg
	apiKey string
}

// send makes the call, and makes it again while ElevenLabs is busy or has too many requests of the
// account. A connection that breaks is not tried again, since the audio may have been made and charged.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	for try := 1; ; try++ {
		res, err := c.once(ctx, method, c.BaseURL+path+"?"+query.Encode(), data)
		var failed *apiError
		if err == nil || !errors.As(err, &failed) || !failed.temporary() || try == maxTries {
			return res, err
		}
		if err := c.sleep(ctx, max(failed.retryAfter, time.Duration(try)*c.RetryEvery)); err != nil {
			return nil, err
		}
	}
}

func (c *client) once(ctx context.Context, method, address string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("xi-api-key", c.apiKey)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call elevenlabs: %w", err)
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return nil, newAPIError(res, data)
}

// sleep waits a little more than d, so that many workflows do not call at the same moment.
func (c *client) sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d + rand.N(c.RetryEvery/2+1)) //nolint:gosec // not a secret
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// newAPIError reads "detail": an object with a code and a message, or a list of wrong fields.
func newAPIError(res *http.Response, body []byte) *apiError {
	e := &apiError{status: res.StatusCode}
	var answer struct {
		Detail json.RawMessage `json:"detail"`
	}
	var detail struct {
		Code    string `json:"code"`
		Status  string `json:"status"` // the older name of code
		Message string `json:"message"`
	}
	text := body
	if json.Unmarshal(body, &answer) == nil && len(answer.Detail) > 0 {
		text = answer.Detail
		if json.Unmarshal(answer.Detail, &detail) == nil && detail.Message != "" {
			e.code, text = detail.Code, []byte(detail.Message)
			if e.code == "" {
				e.code = detail.Status
			}
		}
	}
	e.message = strings.TrimSpace(strings.ToValidUTF8(string(text[:min(len(text), maxErrorText)]), ""))
	if e.message == "" {
		e.message = http.StatusText(res.StatusCode)
	}
	if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
		e.retryAfter = min(time.Duration(seconds)*time.Second, maxRetryAfter)
	}
	return e
}

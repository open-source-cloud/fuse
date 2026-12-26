package higgsfield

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

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
)

const (
	maxAnswer     = 10 << 20
	maxErrorText  = 500
	maxAttempts   = 8
	maxRetryAfter = time.Minute
	answerTimeout = time.Minute
)

var (
	errTimeout = errors.New("higgsfield did not finish in time")
	errAddress = errors.New("higgsfield returned an unexpected address")
)

// apiError is an answer that is not a success. It never holds the key.
type apiError struct {
	status     int
	detail     string
	retryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("higgsfield answered %d: %s", e.status, e.detail)
}

// call is one request to the API.
type call struct {
	method, address string
	body            any
	// key is the Idempotency-Key, with which a repeated request makes nothing new.
	key string
}

// client makes calls with the key of one node.
type client struct {
	*higgsfieldPkg
	apiKey string
}

// do makes the call and decodes the JSON answer. It tries again when Higgsfield is busy or fails.
// That is safe for every call here: a generation has a key, and the others are free.
func (c *client) do(ctx context.Context, r call, into any) error {
	body, err := json.Marshal(r.body)
	if err != nil {
		return err
	}
	return c.repeat(ctx, func() error {
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, r.method, r.address, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Key "+c.apiKey)
		req.Header.Set("Content-Type", "application/json")
		if r.key != "" {
			req.Header.Set(transport.IdempotencyHeader, r.key)
		}
		res, err := c.send(req)
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		data, err := cloud.ReadLimited(res.Body, res.ContentLength, maxAnswer)
		if err != nil {
			return fmt.Errorf("read the answer of higgsfield: %w", err)
		}
		if into == nil {
			return nil
		}
		if err := json.Unmarshal(data, into); err != nil {
			return &apiError{status: res.StatusCode, detail: "the answer is not JSON"}
		}
		return nil
	})
}

// send makes a request and turns a failed answer into an error.
func (c *client) send(req *http.Request) (*http.Response, error) {
	res, err := c.HTTPClient.Do(req)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err // the address of a file may carry a signature
		}
		return nil, fmt.Errorf("call higgsfield: %w", err)
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	failed := &apiError{status: res.StatusCode, detail: errorDetail(res.StatusCode, data)}
	if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
		failed.retryAfter = min(time.Duration(seconds)*time.Second, maxRetryAfter)
	}
	return nil, failed
}

// repeat runs fn until it works, fails for good, or was tried too often.
func (c *client) repeat(ctx context.Context, fn func() error) error {
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		wait := time.Duration(attempt) * c.PollEvery
		var failed *apiError
		if errors.As(err, &failed) {
			if failed.status != http.StatusTooManyRequests && failed.status < 500 {
				return err
			}
			wait = max(wait, failed.retryAfter)
		}
		if attempt == maxAttempts || ctx.Err() != nil {
			return err
		}
		if sleepErr := c.sleep(ctx, wait); sleepErr != nil {
			return sleepErr
		}
	}
}

// sleep waits a little more than d, so that many workflows do not call at the same moment.
func (c *client) sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d + rand.N(c.PollEvery/4+1)) //nolint:gosec // not a secret
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ours checks an address before the key is sent to it: only the host of the API gets it.
func (c *client) ours(address string) (string, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return "", errAddress
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != base.Scheme || u.Host != base.Host || u.User != nil {
		return "", errAddress
	}
	return address, nil
}

// encrypted checks an address of a file, which gets no key.
func (c *client) encrypted(address string) (string, error) {
	if u, err := url.Parse(address); err == nil && u.Scheme == "https" && u.Host != "" {
		return address, nil
	}
	return c.ours(address)
}

// errorDetail reads "detail", which is a text, an object with a message or a list of problems.
func errorDetail(status int, body []byte) string {
	var answer struct {
		Detail json.RawMessage `json:"detail"`
	}
	text := string(body)
	if json.Unmarshal(body, &answer) == nil && len(answer.Detail) > 0 {
		var message struct {
			Message string `json:"message"`
		}
		switch {
		case json.Unmarshal(answer.Detail, &text) == nil:
		case json.Unmarshal(answer.Detail, &message) == nil && message.Message != "":
			text = message.Message
		default:
			text = string(answer.Detail)
		}
	}
	text = strings.TrimSpace(strings.ToValidUTF8(text[:min(len(text), maxErrorText)], ""))
	if text == "" {
		return http.StatusText(status)
	}
	return text
}

package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

// DefaultAPIBase is the Telegram Bot API endpoint
const DefaultAPIBase = "https://api.telegram.org"

var (
	// ErrTokenRequired is returned when the bot token input is missing
	ErrTokenRequired = errors.New("token is required: map the bot token from a credential")
)

// APIError is an error answer from the Bot API. RetryAfter is set on 429 (rate limited).
type APIError struct {
	Method      string
	Code        int
	Description string
	RetryAfter  int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram %s: %d %s", e.Method, e.Code, e.Description)
}

// client calls the Bot API. The token is part of the URL, so errors never include the URL.
type client struct {
	base string
	http *http.Client
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// upload is a file sent as multipart form data
type upload struct {
	field string
	name  string
	data  []byte
}

func (c *client) url(token, method string) string {
	return strings.TrimRight(c.base, "/") + "/bot" + token + "/" + method
}

// call sends params as JSON, or as multipart form data when a file is uploaded.
func (c *client) call(ctx context.Context, token, method string, params map[string]any, file *upload) (any, error) {
	if token == "" {
		return nil, ErrTokenRequired
	}
	body, contentType, err := encode(params, file)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(token, method), body)
	if err != nil {
		return nil, fmt.Errorf("telegram %s: build request", method)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram %s: request failed: %w", method, unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	var out apiResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 20<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("telegram %s: invalid response (HTTP %d)", method, resp.StatusCode)
	}
	if !out.OK {
		return nil, &APIError{Method: method, Code: out.ErrorCode, Description: out.Description, RetryAfter: out.Parameters.RetryAfter}
	}
	var result any
	if len(out.Result) > 0 {
		if err := json.Unmarshal(out.Result, &result); err != nil {
			return nil, fmt.Errorf("telegram %s: invalid result", method)
		}
	}
	return result, nil
}

// download fetches a file by its file_path (from getFile).
func (c *client) download(ctx context.Context, token, filePath string, maxBytes int64) ([]byte, error) {
	u := strings.TrimRight(c.base, "/") + "/file/bot" + token + "/" + strings.TrimLeft(filePath, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("telegram download: build request")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram download: request failed: %w", unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telegram download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("telegram download: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("telegram download: file is larger than %d bytes", maxBytes)
	}
	return data, nil
}

// unwrapURLError drops the *url.Error wrapper, whose message carries the URL and so the token.
func unwrapURLError(err error) error {
	var urlErr interface{ Unwrap() error }
	if errors.As(err, &urlErr) {
		if inner := urlErr.Unwrap(); inner != nil {
			if errors.Is(inner, context.DeadlineExceeded) {
				return errors.New("timeout")
			}
			return inner
		}
	}
	return err
}

func encode(params map[string]any, file *upload) (io.Reader, string, error) {
	if file == nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, "", err
		}
		return bytes.NewReader(raw), "application/json", nil
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range params {
		value, ok := v.(string)
		if !ok {
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, "", err
			}
			value = string(raw)
		}
		if err := w.WriteField(k, value); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreateFormFile(file.field, file.name)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(file.data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}

func newHTTPClient() *http.Client {
	// Long polling (getUpdates) holds the request open, so the timeout comes from the context.
	return &http.Client{Timeout: 0, Transport: http.DefaultTransport}
}

func contextFor(seconds int, def time.Duration) (context.Context, context.CancelFunc) {
	d := def
	if seconds > 0 {
		d = time.Duration(seconds) * time.Second
	}
	return context.WithTimeout(context.Background(), d)
}

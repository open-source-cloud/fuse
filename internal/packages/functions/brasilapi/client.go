package brasilapi

import (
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

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const userAgent = "fuse-brasilapi"

// maxResponseBytes caps the response body read from BrasilAPI (some lists, like
// NCM or IBPT tables, are several megabytes).
const maxResponseBytes = 64 << 20

// ErrMissingParam is returned when a required input is empty
var ErrMissingParam = errors.New("missing required parameter")

type client struct {
	baseURL string
	http    *http.Client
}

// function builds the workflow function that calls one endpoint
func (c *client) function(ep Endpoint) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		target, err := c.buildURL(ep, execInfo.Input)
		if err != nil {
			return failure(err.Error(), 0, nil), nil
		}

		timeout := execInfo.Input.GetInt("timeout")
		if timeout <= 0 {
			timeout = defaultTimeoutSeconds
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
		defer cancel()

		status, data, err := c.get(ctx, target)
		if err != nil {
			return failure(err.Error(), status, data), nil
		}
		if status < 200 || status > 299 {
			return failure(errorMessage(status, data), status, data), nil
		}

		return workflow.NewFunctionResult(workflow.FunctionSuccess, map[string]any{
			"data":   data,
			"status": status,
		}), nil
	}
}

func failure(message string, status int, data any) workflow.FunctionResult {
	return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{
		"error":  message,
		"status": status,
		"data":   data,
	})
}

// buildURL fills the path placeholders and the query string from the input
func (c *client) buildURL(ep Endpoint, input *workflow.FunctionInput) (string, error) {
	path := ep.Path
	query := url.Values{}

	for _, p := range ep.Params {
		value := inputString(input, p.Name)
		if value == "" {
			if p.Required {
				return "", fmt.Errorf("%w: %s", ErrMissingParam, p.Name)
			}
			continue
		}
		switch p.In {
		case InPath:
			path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(value), 1)
		case InQuery:
			query.Set(p.Name, value)
		}
	}

	target := strings.TrimRight(c.baseURL, "/") + path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return target, nil
}

// get calls BrasilAPI and decodes the JSON body. Non-JSON bodies come back as a string.
func (c *client) get(ctx context.Context, target string) (int, any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(body) == 0 {
		return resp.StatusCode, nil, nil
	}

	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		return resp.StatusCode, string(body), nil
	}
	return resp.StatusCode, data, nil
}

// errorMessage prefers the message BrasilAPI sends in its error body
func errorMessage(status int, data any) string {
	if body, ok := data.(map[string]any); ok {
		if msg, ok := body["message"].(string); ok && msg != "" {
			return msg
		}
	}
	return fmt.Sprintf("brasilapi returned status %d", status)
}

// inputString reads an input as text, accepting numbers and booleans so a CEP
// or a year can be mapped from a numeric flow value.
func inputString(input *workflow.FunctionInput, key string) string {
	if s := strings.TrimSpace(input.GetStr(key)); s != "" {
		return s
	}
	switch v := input.Get(key).(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

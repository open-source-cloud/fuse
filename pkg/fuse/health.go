package fuse

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// Health calls GET /health.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	var out Health
	if err := c.do(ctx, http.MethodGet, "/health", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Ready calls GET /readyz. When the engine is not ready it answers 503: Ready then returns the
// decoded checks together with the *APIError, so callers can see which check failed.
func (c *Client) Ready(ctx context.Context) (*Readiness, error) {
	var out Readiness
	err := c.do(ctx, http.MethodGet, "/readyz", nil, nil, &out)
	if err == nil {
		return &out, nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusServiceUnavailable {
		if jsonErr := json.Unmarshal(apiErr.Body, &out); jsonErr == nil && out.Status != "" {
			return &out, err
		}
	}
	return nil, err
}

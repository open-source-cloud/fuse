package fuse

import (
	"context"
	"errors"
	"net/http"
)

// ListAPIKeys lists API keys without their secrets (GET /v1/api-keys). Needs the admin scope.
func (c *Client) ListAPIKeys(ctx context.Context) (*APIKeyList, error) {
	var out APIKeyList
	if err := c.do(ctx, http.MethodGet, "/v1/api-keys", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateAPIKey creates an API key (POST /v1/api-keys). The plaintext key is in the response
// Key field and cannot be read again. Needs the admin scope.
func (c *Client) CreateAPIKey(ctx context.Context, req CreateAPIKeyRequest) (*CreateAPIKeyResponse, error) {
	if req.Name == "" {
		return nil, errors.New("fuse: API key name is required")
	}
	var out CreateAPIKeyResponse
	if err := c.do(ctx, http.MethodPost, "/v1/api-keys", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetAPIKey returns one API key without its secret (GET /v1/api-keys/{id}). Needs the admin
// scope.
func (c *Client) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	var out APIKey
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "api-keys", id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeAPIKey revokes an API key (DELETE /v1/api-keys/{id}). Requests that use it fail from
// the next one on. Needs the admin scope.
func (c *Client) RevokeAPIKey(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, pathEscape("v1", "api-keys", id), nil, nil, nil)
}

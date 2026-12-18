package fuse

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// ListEnvironments lists the environments (GET /v1/environments).
func (c *Client) ListEnvironments(ctx context.Context) (*EnvironmentList, error) {
	var out EnvironmentList
	if err := c.do(ctx, http.MethodGet, "/v1/environments", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetEnvironment returns one environment (GET /v1/environments/{name}).
func (c *Client) GetEnvironment(ctx context.Context, name string) (*Environment, error) {
	var out Environment
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "environments", name), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpsertEnvironment creates or updates an environment (PUT /v1/environments/{name}). When
// env.Name is empty it is set to name.
func (c *Client) UpsertEnvironment(ctx context.Context, name string, env Environment) (*UpsertEnvironmentResponse, error) {
	if name == "" {
		return nil, errors.New("fuse: environment name is required")
	}
	if env.Name == "" {
		env.Name = name
	}
	var out UpsertEnvironmentResponse
	if err := c.do(ctx, http.MethodPut, pathEscape("v1", "environments", name), nil, env, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteEnvironment removes an environment (DELETE /v1/environments/{name}).
func (c *Client) DeleteEnvironment(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, pathEscape("v1", "environments", name), nil, nil, nil)
}

// ListCredentials lists credential metadata (GET /v1/credentials). Values are never returned.
func (c *Client) ListCredentials(ctx context.Context) (*CredentialList, error) {
	var out CredentialList
	if err := c.do(ctx, http.MethodGet, "/v1/credentials", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetCredential returns the metadata of one credential (GET /v1/credentials/{id}).
func (c *Client) GetCredential(ctx context.Context, id string) (*Credential, error) {
	var out Credential
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "credentials", id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpsertCredential writes a credential (PUT /v1/credentials/{id}). The field values are stored
// for environment; an empty environment uses the engine default.
func (c *Client) UpsertCredential(ctx context.Context, id, environment string, req UpsertCredentialRequest) (*UpsertCredentialResponse, error) {
	if id == "" {
		return nil, errors.New("fuse: credential id is required")
	}
	var out UpsertCredentialResponse
	if err := c.do(ctx, http.MethodPut, pathEscape("v1", "credentials", id), environmentQuery(environment), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteCredential removes a credential's values for environment (DELETE /v1/credentials/{id}).
// An empty environment uses the engine default.
func (c *Client) DeleteCredential(ctx context.Context, id, environment string) error {
	return c.do(ctx, http.MethodDelete, pathEscape("v1", "credentials", id), environmentQuery(environment), nil, nil)
}

func environmentQuery(environment string) url.Values {
	if environment == "" {
		return nil
	}
	return url.Values{"environment": {environment}}
}

package fuse

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// UpsertSchema creates or replaces a workflow schema (PUT /v1/schemas/{schemaID}). When
// schema.ID is empty it is set to schemaID.
func (c *Client) UpsertSchema(ctx context.Context, schemaID string, schema Schema) (*UpsertSchemaResponse, error) {
	if schemaID == "" {
		return nil, errors.New("fuse: schemaID is required")
	}
	if schema.ID == "" {
		schema.ID = schemaID
	}
	return c.upsertSchema(ctx, schemaID, schema, "")
}

// UpsertSchemaJSON creates or replaces a workflow schema from its raw JSON, for example a file
// under examples/workflows.
func (c *Client) UpsertSchemaJSON(ctx context.Context, schemaID string, schema json.RawMessage) (*UpsertSchemaResponse, error) {
	return c.UpsertSchemaJSONWithComment(ctx, schemaID, schema, "")
}

// UpsertSchemaJSONWithComment is UpsertSchemaJSON with a comment on the new version, such as the
// commit it comes from. ListSchemaVersions returns it. Engines before v0.37.0 ignore it.
func (c *Client) UpsertSchemaJSONWithComment(ctx context.Context, schemaID string, schema json.RawMessage, comment string) (*UpsertSchemaResponse, error) {
	if schemaID == "" {
		return nil, errors.New("fuse: schemaID is required")
	}
	if !json.Valid(schema) {
		return nil, errors.New("fuse: schema is not valid JSON")
	}
	return c.upsertSchema(ctx, schemaID, schema, comment)
}

func (c *Client) upsertSchema(ctx context.Context, schemaID string, body any, comment string) (*UpsertSchemaResponse, error) {
	var query url.Values
	if comment != "" {
		query = url.Values{"comment": {comment}}
	}
	var out UpsertSchemaResponse
	if err := c.do(ctx, http.MethodPut, pathEscape("v1", "schemas", schemaID), query, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ValidateSchema checks a workflow schema without saving it
// (POST /v1/schemas/{schemaID}/validate) and returns every problem.
func (c *Client) ValidateSchema(ctx context.Context, schemaID string, schema Schema) (*ValidateSchemaResponse, error) {
	return c.validateSchema(ctx, schemaID, schema)
}

// ValidateSchemaJSON is ValidateSchema with the raw JSON of the schema. It also reports unknown
// fields and values of the wrong type.
func (c *Client) ValidateSchemaJSON(ctx context.Context, schemaID string, schema json.RawMessage) (*ValidateSchemaResponse, error) {
	if !json.Valid(schema) {
		return nil, errors.New("fuse: schema is not valid JSON")
	}
	return c.validateSchema(ctx, schemaID, schema)
}

func (c *Client) validateSchema(ctx context.Context, schemaID string, body any) (*ValidateSchemaResponse, error) {
	if schemaID == "" {
		return nil, errors.New("fuse: schemaID is required")
	}
	var out ValidateSchemaResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "validate"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSchema returns the active version of a schema (GET /v1/schemas/{schemaID}).
func (c *Client) GetSchema(ctx context.Context, schemaID string) (*Schema, error) {
	var out Schema
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSchemaJSON is GetSchema with the raw JSON, which also has the fields that this version of the
// SDK does not know.
func (c *Client) GetSchemaJSON(ctx context.Context, schemaID string) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID), nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DisableSchema turns a workflow off, so nothing starts it until EnableSchema
// (POST /v1/schemas/{schemaID}/disable). Executions that started go on. The reason is optional.
func (c *Client) DisableSchema(ctx context.Context, schemaID, reason string) (*SchemaStateResponse, error) {
	body := struct {
		Reason string `json:"reason,omitempty"`
	}{reason}
	var out SchemaStateResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "disable"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EnableSchema turns a workflow on again (POST /v1/schemas/{schemaID}/enable).
func (c *Client) EnableSchema(ctx context.Context, schemaID string) (*SchemaStateResponse, error) {
	var out SchemaStateResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "enable"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSchema deletes a workflow and keeps its past executions (DELETE /v1/schemas/{schemaID}). When
// other workflows start it, it is only deleted with force.
func (c *Client) DeleteSchema(ctx context.Context, schemaID string, force bool) (*DeleteSchemaResponse, error) {
	var query url.Values
	if force {
		query = url.Values{"force": {"true"}}
	}
	var out DeleteSchemaResponse
	if err := c.do(ctx, http.MethodDelete, pathEscape("v1", "schemas", schemaID), query, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSchemas lists every schema (GET /v1/schemas).
func (c *Client) ListSchemas(ctx context.Context) (*SchemaList, error) {
	var out SchemaList
	if err := c.do(ctx, http.MethodGet, "/v1/schemas", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSchemaVersions lists the stored versions of a schema
// (GET /v1/schemas/{schemaID}/versions).
func (c *Client) ListSchemaVersions(ctx context.Context, schemaID string) (*SchemaVersionList, error) {
	var out SchemaVersionList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID, "versions"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSchemaVersion returns one version of a schema
// (GET /v1/schemas/{schemaID}/versions/{version}).
func (c *Client) GetSchemaVersion(ctx context.Context, schemaID string, version int) (*SchemaVersion, error) {
	var out SchemaVersion
	path := pathEscape("v1", "schemas", schemaID, "versions", strconv.Itoa(version))
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ActivateSchemaVersion makes a stored version the active one
// (POST /v1/schemas/{schemaID}/versions/{version}/activate).
func (c *Client) ActivateSchemaVersion(ctx context.Context, schemaID string, version int) (*ActivateVersionResponse, error) {
	var out ActivateVersionResponse
	path := pathEscape("v1", "schemas", schemaID, "versions", strconv.Itoa(version), "activate")
	if err := c.do(ctx, http.MethodPost, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RollbackSchema restores an earlier version as a new active version
// (POST /v1/schemas/{schemaID}/rollback).
func (c *Client) RollbackSchema(ctx context.Context, schemaID string, req RollbackSchemaRequest) (*RollbackSchemaResponse, error) {
	var out RollbackSchemaResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "rollback"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

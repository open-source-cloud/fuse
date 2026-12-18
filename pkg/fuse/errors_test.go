package fuse_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func TestAPIError_DecodesEngineErrorBody(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusNotFound, `{"message":"workflow not found","code":"ENTITY_NOT_FOUND","fields":[]}`)
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.GetWorkflow(context.Background(), "missing")

	// Assert
	var apiErr *fuse.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
	assert.Equal(t, fuse.CodeEntityNotFound, apiErr.Code)
	assert.Equal(t, "workflow not found", apiErr.Message)
	assert.Equal(t, http.MethodGet, apiErr.Method)
	assert.Equal(t, "/v1/workflows/missing", apiErr.Path)
	assert.True(t, fuse.IsNotFound(err))
	assert.Equal(t, "fuse: GET /v1/workflows/missing: 404 ENTITY_NOT_FOUND: workflow not found", err.Error())
}

func TestAPIError_NonJSONBody(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusBadGateway, "upstream down\n")
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.ListSchemas(context.Background())

	// Assert
	var apiErr *fuse.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "upstream down", apiErr.Message)
	assert.Empty(t, apiErr.Code)
	assert.Equal(t, "fuse: GET /v1/schemas: 502: upstream down", err.Error())
}

func TestAPIError_EmptyBodyUsesStatusText(t *testing.T) {
	err := &fuse.APIError{StatusCode: http.StatusUnauthorized, Method: "GET", Path: "/v1/schemas"}
	assert.Equal(t, "fuse: GET /v1/schemas: 401: Unauthorized", err.Error())
}

func TestStatusHelpers(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		notFound     bool
		badRequest   bool
		unauthorized bool
		forbidden    bool
		status       int
	}{
		{name: "not found", err: &fuse.APIError{StatusCode: 404}, notFound: true, status: 404},
		{name: "bad request", err: &fuse.APIError{StatusCode: 400}, badRequest: true, status: 400},
		{name: "unauthorized", err: &fuse.APIError{StatusCode: 401}, unauthorized: true, status: 401},
		{name: "forbidden", err: &fuse.APIError{StatusCode: 403}, forbidden: true, status: 403},
		{name: "wrapped", err: fmt.Errorf("sync: %w", &fuse.APIError{StatusCode: 404}), notFound: true, status: 404},
		{name: "plain error", err: errors.New("boom")},
		{name: "nil", err: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.notFound, fuse.IsNotFound(tt.err))
			assert.Equal(t, tt.badRequest, fuse.IsBadRequest(tt.err))
			assert.Equal(t, tt.unauthorized, fuse.IsUnauthorized(tt.err))
			assert.Equal(t, tt.forbidden, fuse.IsForbidden(tt.err))
			assert.Equal(t, tt.status, fuse.StatusCode(tt.err))
		})
	}
}

func TestAPIError_DecodesAuthErrorCodes(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{name: "missing key", status: http.StatusUnauthorized, body: `{"message":"invalid API key","code":"UNAUTHORIZED","fields":[]}`, code: fuse.CodeUnauthorized},
		{name: "missing scope", status: http.StatusForbidden, body: `{"message":"API key lacks the admin scope","code":"FORBIDDEN","fields":[]}`, code: fuse.CodeForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv, _ := newFakeEngine(t, tt.status, tt.body)
			c := newTestClient(t, srv.URL)

			// Act
			_, err := c.ListAPIKeys(context.Background())

			// Assert
			var apiErr *fuse.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tt.code, apiErr.Code)
			assert.Equal(t, tt.status == http.StatusUnauthorized, fuse.IsUnauthorized(err))
			assert.Equal(t, tt.status == http.StatusForbidden, fuse.IsForbidden(err))
		})
	}
}

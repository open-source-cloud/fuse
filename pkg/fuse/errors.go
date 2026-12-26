package fuse

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Error codes the engine puts in the "code" field of an error body.
const (
	CodeBadRequest     = "BAD_REQUEST"
	CodeEntityNotFound = "ENTITY_NOT_FOUND"
	CodeInternalError  = "INTERNAL_SERVER_ERROR"
	// CodeUnauthorized comes with a 401: the API key is missing or invalid.
	CodeUnauthorized = "UNAUTHORIZED"
	// CodeForbidden comes with a 403: the API key lacks the scope the request needs.
	CodeForbidden = "FORBIDDEN"
	// CodeInvalidInput is a 400 for data that does not fit the schema a workflow declares.
	CodeInvalidInput = "INVALID_INPUT"
	// CodeWorkflowDisabled is a 409 for a new execution of a workflow that is turned off.
	CodeWorkflowDisabled = "WORKFLOW_DISABLED"
	// CodeWorkflowInUse is a 409 for deleting a workflow that others start. Fields has their IDs.
	CodeWorkflowInUse = "WORKFLOW_IN_USE"
	// CodePackageInUse is a 409 for deleting a package that workflows need. Fields has their IDs.
	CodePackageInUse = "PACKAGE_IN_USE"
	// CodeLeaseLost is a 409 for a step that the worker does not have any more.
	CodeLeaseLost = "LEASE_LOST"
)

// APIError is returned when the engine answers with a non-2xx status.
type APIError struct {
	// StatusCode is the HTTP status of the response.
	StatusCode int
	// Method and Path identify the request that failed.
	Method string
	Path   string
	// Code is the engine error code (for example "BAD_REQUEST"), empty when the body had none.
	Code string `json:"code"`
	// Message is the engine error message, or the raw body when it was not JSON.
	Message string `json:"message"`
	// Fields lists the request fields the error refers to, when the engine names them.
	Fields []string `json:"fields"`
	// Problems says what is wrong with each field of data that does not fit a declared schema.
	Problems []FieldProblem `json:"problems"`
	// Body is the raw response body, capped at 64 KiB.
	Body []byte `json:"-"`
}

// FieldProblem is one thing wrong with a field, such as "items.0.quantity" and "must be an integer".
type FieldProblem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Error implements error.
func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	if e.Code != "" {
		return fmt.Sprintf("fuse: %s %s: %d %s: %s", e.Method, e.Path, e.StatusCode, e.Code, msg)
	}
	return fmt.Sprintf("fuse: %s %s: %d: %s", e.Method, e.Path, e.StatusCode, msg)
}

func newAPIError(method, path string, resp *http.Response) *APIError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	apiErr := &APIError{StatusCode: resp.StatusCode, Method: method, Path: path, Body: body}
	if err := json.Unmarshal(body, apiErr); err != nil || (apiErr.Code == "" && apiErr.Message == "") {
		apiErr.Message = strings.TrimSpace(string(body))
	}
	return apiErr
}

// StatusCode returns the HTTP status of err when it is (or wraps) an *APIError, and 0 otherwise.
func StatusCode(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// IsNotFound reports whether err is an API error with status 404.
func IsNotFound(err error) bool { return StatusCode(err) == http.StatusNotFound }

// IsBadRequest reports whether err is an API error with status 400.
func IsBadRequest(err error) bool { return StatusCode(err) == http.StatusBadRequest }

// IsUnauthorized reports whether err is an API error with status 401 (missing or invalid
// API key).
func IsUnauthorized(err error) bool { return StatusCode(err) == http.StatusUnauthorized }

// IsForbidden reports whether err is an API error with status 403 (the API key lacks the
// scope the request needs).
func IsForbidden(err error) bool { return StatusCode(err) == http.StatusForbidden }

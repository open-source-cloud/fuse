// Package dtos provides Data Transfer Objects for HTTP request and response handling.
// It includes standard error response types and validation structures used across the API.
package dtos

import "github.com/open-source-cloud/fuse/internal/datamodel"

// ErrorResponse represents a standard error response
type ErrorResponse struct {
	Message string   `json:"message" example:"Internal server error"`
	Code    string   `json:"code" example:"INTERNAL_SERVER_ERROR"`
	Fields  []string `json:"fields" example:"field1,field2"`
	// Problems says what is wrong with each field, for data that does not fit a declared schema.
	Problems []datamodel.Problem `json:"problems,omitempty"`
}

// WebhookFailure is what the caller of a webhook gets when the workflow failed
type WebhookFailure struct {
	Message    string `json:"message" example:"The workflow did not finish."`
	Code       string `json:"code" example:"WORKFLOW_FAILED"`
	WorkflowID string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
}

// BadRequestError represents a 400 Bad Request error
type BadRequestError ErrorResponse

// NotFoundError represents a 404 Not Found error
type NotFoundError ErrorResponse

// InternalServerErrorResponse represents a 500 Internal Server Error
type InternalServerErrorResponse ErrorResponse

// ValidationErrorResponse represents a 400 Validation Error with field details
type ValidationErrorResponse ErrorResponse

package dtos

import "github.com/open-source-cloud/fuse/internal/workflow"

// ValidateSchemaResponse is the response for POST /v1/schemas/{schemaID}/validate.
type ValidateSchemaResponse struct {
	SchemaID string `json:"schemaId" example:"my-workflow"`
	// Valid is true when a save would accept the schema. It can still have warnings.
	Valid bool `json:"valid" example:"false"`
	// Problems holds every problem found, errors first. Empty when there is none.
	Problems []workflow.SchemaProblem `json:"problems"`
}

// NewValidateSchemaResponse builds the response from the problems of a schema.
func NewValidateSchemaResponse(schemaID string, problems []workflow.SchemaProblem) ValidateSchemaResponse {
	if problems == nil {
		problems = []workflow.SchemaProblem{}
	}
	return ValidateSchemaResponse{SchemaID: schemaID, Valid: !workflow.HasSchemaErrors(problems), Problems: problems}
}

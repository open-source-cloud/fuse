package dtos

import (
	"encoding/json"

	"github.com/open-source-cloud/fuse/internal/packages/openapi"
)

// ImportOpenAPIRequest is the body of POST /v1/packages/openapi. Send the document in spec, or a
// URL to download it from in specUrl.
type ImportOpenAPIRequest struct {
	// Spec is the OpenAPI document: a JSON object, or a string holding JSON or YAML.
	Spec json.RawMessage `json:"spec,omitempty" swaggertype:"object"`
	// SpecURL is downloaded when spec is empty; relative server URLs resolve against it.
	SpecURL string `json:"specUrl,omitempty" example:"https://petstore3.swagger.io/api/v3/openapi.json"`
	// PackageID defaults to a slug of info.title.
	PackageID string `json:"packageId,omitempty" example:"petstore"`
	// BaseURL overrides the document's servers.
	BaseURL string `json:"baseUrl,omitempty" example:"https://petstore3.swagger.io/api/v3"`
	// Operations keeps only these function ids (operationId, sanitized).
	Operations []string `json:"operations,omitempty"`
	// DryRun returns the package without saving it.
	DryRun bool `json:"dryRun,omitempty"`
}

// ImportOpenAPIResponse is the answer of POST /v1/packages/openapi.
type ImportOpenAPIResponse struct {
	Message string                `json:"message" example:"Package imported from OpenAPI"`
	Saved   bool                  `json:"saved" example:"true"`
	Package PackageDTO            `json:"package"`
	Skipped []SkippedOperationDTO `json:"skipped"`
}

// SkippedOperationDTO is an operation left out of the package, and why.
type SkippedOperationDTO struct {
	Method string `json:"method" example:"POST"`
	Path   string `json:"path" example:"/uploads"`
	Reason string `json:"reason" example:"request body multipart/form-data is not supported"`
}

// ToSkippedOperationDTOs converts the converter's skipped operations, never returning nil.
func ToSkippedOperationDTOs(skipped []openapi.SkippedOperation) []SkippedOperationDTO {
	out := make([]SkippedOperationDTO, len(skipped))
	for i, s := range skipped {
		out[i] = SkippedOperationDTO(s)
	}
	return out
}

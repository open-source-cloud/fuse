package dtos

import (
	"encoding/json"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// DataModelDTO is one version of a data model (ADR-0060). Lists leave the schema out.
type DataModelDTO struct {
	ID          string          `json:"id" example:"customer"`
	Version     int             `json:"version" example:"2"`
	Title       string          `json:"title,omitempty" example:"Customer"`
	Description string          `json:"description,omitempty" example:"A customer of the shop"`
	CreatedAt   *time.Time      `json:"createdAt,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty" swaggertype:"object"`
}

// DataModelListResponse is a list of data models.
type DataModelListResponse struct {
	Items []DataModelDTO `json:"items"`
}

// SaveDataModelResponse is the answer to a save. Created is false when the schema equals the latest
// version, which is then the one returned, and on a dry run.
type SaveDataModelResponse struct {
	Created bool         `json:"created" example:"true"`
	Model   DataModelDTO `json:"model"`
}

// DataModelFromSQLRequest is the body of POST /v1/data-models/{modelID}/from-sql.
type DataModelFromSQLRequest struct {
	Driver      string `json:"driver,omitempty" example:"mysql" jsonschema:"postgres (default) or mysql"`
	Credential  string `json:"credential,omitempty" example:"erp" jsonschema:"stored credential whose dsn field is the connection string; write erp.url for another field"`
	Secret      string `json:"secret,omitempty" example:"ERP_DSN" jsonschema:"instead of credential: stored secret that is the connection string"`
	Environment string `json:"environment,omitempty" example:"default" jsonschema:"environment the credential or secret is read from"`
	Table       string `json:"table,omitempty" example:"customers" jsonschema:"table to describe, with its schema if needed: sales.orders"`
	SQL         string `json:"sql,omitempty" example:"SELECT id, name FROM customers" jsonschema:"instead of table: a read query whose columns to describe; an alias with dots makes a nested object"`
	Args        []any  `json:"args,omitempty" jsonschema:"values bound to the placeholders of sql, in order"`
	DryRun      bool   `json:"dryRun,omitempty" jsonschema:"return the schema without saving it"`
}

// ToDataModelDTO converts a data model to its DTO.
func ToDataModelDTO(m *datamodel.Model) DataModelDTO {
	dto := DataModelDTO{ID: m.ID, Version: m.Version, Title: m.Title, Description: m.Description, Schema: m.Schema}
	if !m.CreatedAt.IsZero() {
		dto.CreatedAt = &m.CreatedAt
	}
	return dto
}

// ToDataModelListResponse converts data models, never returning nil items.
func ToDataModelListResponse(models []*datamodel.Model) DataModelListResponse {
	items := make([]DataModelDTO, len(models))
	for i, m := range models {
		items[i] = ToDataModelDTO(m)
	}
	return DataModelListResponse{Items: items}
}

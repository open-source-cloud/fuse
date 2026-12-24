package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

type (
	// DataTableRequest is the body of PUT /v1/data-tables/{table}.
	DataTableRequest struct {
		DataModel   string   `json:"dataModel" example:"product" jsonschema:"data model of a row: product for its latest version, or product@2"`
		Table       string   `json:"table" example:"sales.products" jsonschema:"name of the table in the database, with its schema if needed"`
		Key         []string `json:"key" example:"code,validFrom" jsonschema:"fields of the data model that identify a row"`
		Driver      string   `json:"driver,omitempty" example:"mysql" jsonschema:"postgres (default) or mysql"`
		Credential  string   `json:"credential,omitempty" example:"erp" jsonschema:"stored credential whose dsn field is the connection string; write erp.url for another field"`
		Secret      string   `json:"secret,omitempty" example:"ERP_DSN" jsonschema:"instead of credential: stored secret that is the connection string"`
		Environment string   `json:"environment,omitempty" example:"default" jsonschema:"environment the credential or secret is read from"`
	}

	// DataTableDTO is a table that may be queried (ADR-0087).
	DataTableDTO struct {
		Name string `json:"name" example:"products"`
		DataTableRequest
		CreatedAt time.Time `json:"createdAt"`
		UpdatedAt time.Time `json:"updatedAt"`
	}

	// DataTableListResponse is a list of data tables.
	DataTableListResponse struct {
		Items []DataTableDTO `json:"items"`
	}

	// DataTableQueryRequest is the body of POST and QUERY /v1/data-tables/{table}/query.
	DataTableQueryRequest struct {
		Where  map[string]any       `json:"where,omitempty" jsonschema:"filter, for example {\"code\": {\"startsWith\": \"84\"}, \"or\": [{\"rate\": {\"gt\": \"5\"}}, {\"rate\": null}]}. Operators: eq, ne, in, notIn, gt, gte, lt, lte, startsWith, endsWith, contains, containsIgnoreCase, isNull. Groups: and, or, not. For a list: {\"tags\": {\"some\": {\"eq\": \"new\"}}}. Write whole numbers of more than 15 digits as text"`
		Select []string             `json:"select,omitempty" example:"code,rate" jsonschema:"fields to return; all of them when empty"`
		Sort   []DataTableSortField `json:"sort,omitempty" jsonschema:"fields to sort by; the key when empty"`
		Limit  int                  `json:"limit,omitempty" example:"100" jsonschema:"rows of a page: 100 by default, up to 1000"`
		Cursor string               `json:"cursor,omitempty" jsonschema:"nextCursor of the page before"`
		Total  bool                 `json:"total,omitempty" jsonschema:"also count all rows that fit the filter"`
	}

	// DataTableSortField is a field to sort by.
	DataTableSortField struct {
		Field string `json:"field" example:"validFrom"`
		Desc  bool   `json:"desc,omitempty" example:"true"`
	}

	// DataTableQueryResponse is one page of rows.
	DataTableQueryResponse struct {
		Rows       []any  `json:"rows" swaggertype:"array,object"`
		NextCursor string `json:"nextCursor,omitempty"`
		Total      *int64 `json:"total,omitempty" example:"13000"`
	}
)

// ToDataTableDTO converts a data table to its DTO.
func ToDataTableDTO(t *datamodel.DataTable) DataTableDTO {
	return DataTableDTO{
		Name: t.Name, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		DataTableRequest: DataTableRequest{
			DataModel: t.DataModel, Table: t.Table, Key: t.Key, Driver: t.Driver,
			Credential: t.Credential, Secret: t.Secret, Environment: t.Environment,
		},
	}
}

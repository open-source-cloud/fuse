// Package sql runs parameterized queries and statements on a customer database (Postgres or
// MySQL), for example an ERP without a usable API.
//
// Values from node input are only ever sent as bound parameters, never interpolated into the
// SQL text. sql/query always runs in a read-only transaction; sql/exec can be refused per
// credential with readOnly.
package sql

import (
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the sql package
const PackageID = "fuse/pkg/sql"

// Function ids
const (
	QueryFunctionID = "query"
	ExecFunctionID  = "exec"
)

// New creates the sql package over the connection pools the engine shares.
func New(models *datamodel.Registry) *workflow.Package {
	return NewWithPools(defaultPools, models)
}

// NewWithPools creates the sql package over the given pools. query finds data models in models,
// which may be nil.
func NewWithPools(pools *Pools, models *datamodel.Registry) *workflow.Package {
	f := &functions{Pools: pools, models: models}
	query := workflow.NewFunction(QueryFunctionID, queryMetadata(), f.query)
	query.Metadata.Repeatable = true // it runs in a read-only transaction
	return workflow.NewPackage(
		PackageID,
		query,
		workflow.NewFunction(ExecFunctionID, execMetadata(), f.exec),
	)
}

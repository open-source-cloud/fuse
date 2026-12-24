// Package sql runs parameterized queries and statements on a customer database (Postgres or
// MySQL), for example an ERP without a usable API.
//
// Values from node input are only ever sent as bound parameters, never interpolated into the
// SQL text. sql/query always runs in a read-only transaction; sql/exec can be refused per
// credential with readOnly.
package sql

import "github.com/open-source-cloud/fuse/pkg/workflow"

// PackageID is the id of the sql package
const PackageID = "fuse/pkg/sql"

// Function ids
const (
	QueryFunctionID = "query"
	ExecFunctionID  = "exec"
)

// New creates the sql package with its own connection pools.
func New() *workflow.Package {
	return NewWithPools(defaultPools)
}

// NewWithPools creates the sql package over the given pools.
func NewWithPools(pools *Pools) *workflow.Package {
	query := workflow.NewFunction(QueryFunctionID, queryMetadata(), pools.query)
	query.Metadata.Repeatable = true // it runs in a read-only transaction
	return workflow.NewPackage(
		PackageID,
		query,
		workflow.NewFunction(ExecFunctionID, execMetadata(), pools.exec),
	)
}

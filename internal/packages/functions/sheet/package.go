// Package sheet reads and writes spreadsheets: CSV with encoding/csv and XLSX with excelize.
// Files come from and go to the object store (ADR-0019) by key, or inline for small files.
package sheet

import (
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the sheet package
const PackageID = "fuse/pkg/sheet"

// Function ids
const (
	CSVReadFunctionID    = "csv-read"
	CSVWriteFunctionID   = "csv-write"
	XLSXSheetsFunctionID = "xlsx-sheets"
	XLSXReadFunctionID   = "xlsx-read"
	XLSXWriteFunctionID  = "xlsx-write"
)

// New creates the sheet package. store may be nil, then only inline content works.
func New(store *files.Store) *workflow.Package {
	s := &sheets{files: store}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(CSVReadFunctionID, csvReadMetadata(), s.csvRead),
		workflow.NewFunction(CSVWriteFunctionID, csvWriteMetadata(), s.csvWrite),
		workflow.NewFunction(XLSXSheetsFunctionID, xlsxSheetsMetadata(), s.xlsxSheets),
		workflow.NewFunction(XLSXReadFunctionID, xlsxReadMetadata(), s.xlsxRead),
		workflow.NewFunction(XLSXWriteFunctionID, xlsxWriteMetadata(), s.xlsxWrite),
	).Repeatable()
}

type sheets struct {
	files *files.Store
}

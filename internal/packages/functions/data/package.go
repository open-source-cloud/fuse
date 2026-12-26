// Package data shapes the records a workflow moves between nodes: map, filter, sort, join,
// aggregate, convert and so on. Every function is deterministic and runs in process, with no AI
// model or network; validate and model read the data models saved in the engine (ADR-0060), and
// large sets of rows come from and go to files in the object store (ADR-0090). Expressions use expr-lang, as edge conditions do (ADR-0015),
// under the limits in expression.go.
package data

import (
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the data package
const PackageID = "fuse/pkg/data"

// Function ids
const (
	MapFunctionID       = "map"
	FilterFunctionID    = "filter"
	TransformFunctionID = "transform"
	PickFunctionID      = "pick"
	ConvertFunctionID   = "convert"
	SortFunctionID      = "sort"
	UniqueFunctionID    = "unique"
	AggregateFunctionID = "aggregate"
	ExplodeFunctionID   = "explode"
	JoinFunctionID      = "join"
	PivotFunctionID     = "pivot"
	UnpivotFunctionID   = "unpivot"
	WindowFunctionID    = "window"
	FillFunctionID      = "fill"
	SampleFunctionID    = "sample"
	SliceFunctionID     = "slice"
	CompareFunctionID   = "compare"
	ConcatFunctionID    = "concat"
	MergeFunctionID     = "merge"
	ValidateFunctionID  = "validate"
	ModelFunctionID     = "model"
)

// New creates the data package. validate and model find data models in registry, which may be nil. Files of
// rows are read from and written to store. Without it only values work.
func New(registry *datamodel.Registry, store *files.Store) *workflow.Package {
	saved := models{registry: registry}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(MapFunctionID, mapMetadata(), large(store, mapItems, "rowsFile")),
		workflow.NewFunction(FilterFunctionID, filterMetadata(), large(store, filterItems, "rowsFile")),
		workflow.NewFunction(TransformFunctionID, transformMetadata(), handler(transformData)),
		workflow.NewFunction(PickFunctionID, pickMetadata(), large(store, pickFields, "rowsFile")),
		workflow.NewFunction(ConvertFunctionID, convertMetadata(), large(store, convertItems, "rowsFile")),
		workflow.NewFunction(SortFunctionID, sortMetadata(), large(store, sortItems, "rowsFile")),
		workflow.NewFunction(UniqueFunctionID, uniqueMetadata(), large(store, uniqueItems, "rowsFile")),
		workflow.NewFunction(AggregateFunctionID, aggregateMetadata(), large(store, aggregateItems, "rowsFile")),
		workflow.NewFunction(ExplodeFunctionID, explodeMetadata(), large(store, explodeItems, "rowsFile")),
		workflow.NewFunction(JoinFunctionID, joinMetadata(), large(store, joinItems, "leftFile", "rightFile")),
		workflow.NewFunction(PivotFunctionID, pivotMetadata(), large(store, pivotItems, "rowsFile")),
		workflow.NewFunction(UnpivotFunctionID, unpivotMetadata(), large(store, unpivotItems, "rowsFile")),
		workflow.NewFunction(WindowFunctionID, windowMetadata(), large(store, windowItems, "rowsFile")),
		workflow.NewFunction(FillFunctionID, fillMetadata(), large(store, fillItems, "rowsFile")),
		workflow.NewFunction(SampleFunctionID, sampleMetadata(), large(store, sampleItems, "rowsFile")),
		workflow.NewFunction(SliceFunctionID, sliceMetadata(), large(store, sliceItems, "rowsFile")),
		workflow.NewFunction(CompareFunctionID, compareMetadata(), handler(compareItems)),
		workflow.NewFunction(ConcatFunctionID, concatMetadata(), large(store, concatItems, "rowsFiles")),
		workflow.NewFunction(MergeFunctionID, mergeMetadata(), handler(mergeObjects)),
		workflow.NewFunction(ValidateFunctionID, validateMetadata(), handler(saved.validate)),
		workflow.NewFunction(ModelFunctionID, modelMetadata(), handler(saved.describe)),
	).Repeatable().Resumable() // with files a function works in its own goroutine
}

func metadata(input, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: input,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

func param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

func required(name, typ, description string) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Required: true}
}

const (
	typeList   = "[]any"
	typeObject = "map"
	typeString = "string"
	typeInt    = "int"
	typeBool   = "bool"
	typeAny    = "any"
)

var (
	valuesParam  = param("values", typeObject, "Extra values the expressions can read as values.NAME", nil)
	onErrorParam = param("onError", typeString, "What to do with an item that fails: fail (default) stops the node, skip leaves the item out and lists it in errors", onErrorFail).OneOf(onErrorFail, onErrorSkip)
	itemsOutput  = param("items", typeList, "The resulting list", nil)
	countOutput  = param("count", typeInt, "Number of items in the resulting list", nil)
	errorsOutput = []workflow.ParameterSchema{
		param("errors", typeList, "With onError skip: the first 100 items left out, as {index, error}", nil),
		param("errorCount", typeInt, "With onError skip: how many items were left out", nil),
	}
)

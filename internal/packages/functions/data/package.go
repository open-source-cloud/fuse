// Package data shapes the records a workflow moves between nodes: map, filter, sort, join,
// aggregate, convert and so on. Every function is deterministic and runs in process, with no AI
// model, network or file access; validate and model only read the data models saved in the engine
// (ADR-0060). Expressions use expr-lang, as edge conditions do (ADR-0015),
// under the limits in expression.go.
package data

import (
	"github.com/open-source-cloud/fuse/internal/datamodel"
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
	CompareFunctionID   = "compare"
	ConcatFunctionID    = "concat"
	MergeFunctionID     = "merge"
	ValidateFunctionID  = "validate"
	ModelFunctionID     = "model"
)

// New creates the data package. validate and model find data models in registry, which may be nil.
func New(registry *datamodel.Registry) *workflow.Package {
	saved := models{registry: registry}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(MapFunctionID, mapMetadata(), handler(mapItems)),
		workflow.NewFunction(FilterFunctionID, filterMetadata(), handler(filterItems)),
		workflow.NewFunction(TransformFunctionID, transformMetadata(), handler(transformData)),
		workflow.NewFunction(PickFunctionID, pickMetadata(), handler(pickFields)),
		workflow.NewFunction(ConvertFunctionID, convertMetadata(), handler(convertItems)),
		workflow.NewFunction(SortFunctionID, sortMetadata(), handler(sortItems)),
		workflow.NewFunction(UniqueFunctionID, uniqueMetadata(), handler(uniqueItems)),
		workflow.NewFunction(AggregateFunctionID, aggregateMetadata(), handler(aggregateItems)),
		workflow.NewFunction(ExplodeFunctionID, explodeMetadata(), handler(explodeItems)),
		workflow.NewFunction(JoinFunctionID, joinMetadata(), handler(joinItems)),
		workflow.NewFunction(CompareFunctionID, compareMetadata(), handler(compareItems)),
		workflow.NewFunction(ConcatFunctionID, concatMetadata(), handler(concatItems)),
		workflow.NewFunction(MergeFunctionID, mergeMetadata(), handler(mergeObjects)),
		workflow.NewFunction(ValidateFunctionID, validateMetadata(), handler(saved.validate)),
		workflow.NewFunction(ModelFunctionID, modelMetadata(), handler(saved.describe)),
	).Repeatable()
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
	itemsParam   = required("items", typeList, "The list to work on")
	valuesParam  = param("values", typeObject, "Extra values the expressions can read as values.NAME", nil)
	onErrorParam = param("onError", typeString, "What to do with an item that fails: fail (default) stops the node, skip leaves the item out and lists it in errors", onErrorFail)
	itemsOutput  = param("items", typeList, "The resulting list", nil)
	countOutput  = param("count", typeInt, "Number of items in the resulting list", nil)
	errorsOutput = []workflow.ParameterSchema{
		param("errors", typeList, "With onError skip: the first 100 items left out, as {index, error}", nil),
		param("errorCount", typeInt, "With onError skip: how many items were left out", nil),
	}
)

// Package fiscal reads Brazilian fiscal notes (NF-e, NFC-e and NFS-e) from their XML.
// Every value in the output is copied from the file by code. A model may only help to find where a
// value is, in a layout the package does not know (ADR-0049).
package fiscal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the fiscal package.
const PackageID = "fuse/pkg/fiscal"

// Function ids.
const (
	ReadXMLFunctionID    = "read-xml"
	ReadAnyXMLFunctionID = "read-any-xml"
)

const (
	maxFileSize int64 = 10 << 20
	loadTimeout       = 30 * time.Second
)

// ErrPathsInvalid is returned when the paths input is not a map of field name to XML path.
var ErrPathsInvalid = errors.New("paths must map field names to XML paths")

type fiscal struct {
	files     *files.Store
	providers llm.Registry
	usage     ai.UsageRecorder
}

// New creates the fiscal package. store may be nil, then only inline content works.
func New(store *files.Store, providers llm.Registry, usage ai.UsageRecorder) *workflow.Package {
	if store == nil {
		store = files.New(nil)
	}
	f := &fiscal{files: store.WithMaxSize(maxFileSize), providers: providers, usage: usage}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(ReadXMLFunctionID, readXMLMetadata(), f.readXML),
		workflow.NewFunction(ReadAnyXMLFunctionID, readAnyXMLMetadata(), f.readAnyXML).Resumable(),
	).Repeatable()
}

func fileParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{Name: "file", Type: "string", Required: false, Description: "Object store key of the XML file"},
		{Name: "content", Type: "string", Required: false, Description: "The XML as text, instead of file"},
		{Name: "contentBase64", Type: "string", Required: false, Description: "The XML in base64, instead of file"},
	}
}

func outputMetadata(extra ...workflow.ParameterSchema) workflow.OutputMetadata {
	return workflow.OutputMetadata{
		Parameters: append([]workflow.ParameterSchema{
			{Name: "layout", Type: "string", Required: true, Description: "nfe, nfse-nacional, abrasf or unknown"},
			{Name: "notes", Type: "array", Required: true, Description: "The notes of the file. Amounts and quantities are decimal text, such as '1234.50'"},
			{Name: "count", Type: "int", Required: true, Description: "How many notes the file has"},
		}, extra...),
		Edges:                  []workflow.OutputEdgeMetadata{},
		ConditionalOutput:      true,
		ConditionalOutputField: "layout",
	}
}

func readXMLMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: append(fileParameters(),
				workflow.ParameterSchema{Name: "paths", Type: "map", Required: false, Description: "For a layout the package does not know: where each field is, as returned in paths by read-any-xml"}),
			Edges: workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: outputMetadata(),
	}
}

func readAnyXMLMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: append(fileParameters(),
				workflow.ParameterSchema{Name: "provider", Type: "string", Required: false, Description: "Provider registry key. Defaults to the configured default provider"},
				workflow.ParameterSchema{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
				workflow.ParameterSchema{Name: "fallbackModels", Type: "array", Required: false, Description: "Models to try, in order, when the first one fails: a list of model ids or of {provider, model}"}),
			Edges: workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: outputMetadata(
			workflow.ParameterSchema{Name: "paths", Type: "map", Required: false, Description: "Where a model found each field, when the layout is unknown. Check them once, then give them to read-xml for files of the same layout"},
			workflow.ParameterSchema{Name: "model", Type: "string", Required: false, Description: "The model that found the fields, when the layout is unknown"},
			workflow.ParameterSchema{Name: "usage", Type: "map", Required: false, Description: "Token usage, when a model was asked"},
		),
	}
}

func (f *fiscal) load(execInfo *workflow.ExecutionInfo) (*element, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	data, err := f.files.Load(ctx, execInfo.Input.GetStr, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
	if err != nil {
		return nil, err
	}
	return parseXML(data)
}

func (f *fiscal) readXML(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	root, err := f.load(execInfo)
	if err != nil {
		return failed(ReadXMLFunctionID, err)
	}
	layout, notes, err := readNotes(root)
	if errors.Is(err, ErrUnknownLayout) && execInfo.Input.Get("paths") != nil {
		var paths map[string]string
		if paths, err = pathsInput(execInfo.Input); err == nil {
			layout, notes, err = readWithPaths(root, paths)
		}
	}
	if err != nil {
		return failed(ReadXMLFunctionID, err)
	}
	return workflow.NewFunctionResultSuccessWith(output(layout, notes)), nil
}

func (f *fiscal) readAnyXML(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	root, err := f.load(execInfo)
	if err != nil {
		return failed(ReadAnyXMLFunctionID, err)
	}
	layout, notes, err := readNotes(root)
	if err == nil {
		return workflow.NewFunctionResultSuccessWith(output(layout, notes)), nil
	}
	if !errors.Is(err, ErrUnknownLayout) {
		return failed(ReadAnyXMLFunctionID, err)
	}
	return ai.RunStructured(execInfo, f.providers, f.usage, locateRequest(root), func(answer map[string]any) (map[string]any, error) {
		paths := pathsOf(answer)
		layout, notes, err := readWithPaths(root, paths)
		if err != nil {
			return nil, err
		}
		out := output(layout, notes)
		out["paths"] = answer
		return out, nil
	})
}

func pathsInput(input *workflow.FunctionInput) (map[string]string, error) {
	raw, ok := input.Get("paths").(map[string]any)
	if !ok || len(raw) == 0 {
		return nil, ErrPathsInvalid
	}
	paths := pathsOf(raw)
	if len(paths) != len(raw) {
		return nil, ErrPathsInvalid
	}
	return paths, nil
}

// pathsOf keeps the entries of raw that are text.
func pathsOf(raw map[string]any) map[string]string {
	paths := make(map[string]string, len(raw))
	for name, value := range raw {
		if path, ok := value.(string); ok && path != "" {
			paths[name] = path
		}
	}
	return paths
}

func output(layout string, notes []any) map[string]any {
	return map[string]any{"layout": layout, "notes": notes, "count": len(notes)}
}

func failed(function string, err error) (workflow.FunctionResult, error) {
	return workflow.NewFunctionResultError(fmt.Errorf("fiscal/%s: %w", function, err))
}

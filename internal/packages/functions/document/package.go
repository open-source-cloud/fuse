// Package document makes PDF, Word and PowerPoint files from Markdown, with data filled in.
package document

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/document"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the document package
const PackageID = "fuse/pkg/document"

// Function ids
const (
	ToPDFFunctionID  = "to-pdf"
	ToDOCXFunctionID = "to-docx"
	ToPPTXFunctionID = "to-pptx"
)

// maxInlineBytes is the largest file returned inline. Outputs are saved with the run.
const maxInlineBytes = 1 << 20

var (
	// ErrMarkdownRequired is returned when there is nothing to write
	ErrMarkdownRequired = errors.New("markdown or template is required")
	// ErrBadData is returned when data is not an object
	ErrBadData = errors.New("data must be an object")
	// ErrInlineTooLarge is returned for a file over maxInlineBytes without an output key
	ErrInlineTooLarge = errors.New("the file is over 1 MiB, set output to write it to the object store")
)

// New creates the document package. store may be nil, then only inline content works.
func New(store *files.Store) *workflow.Package {
	d := &documents{files: store}
	missing := param("missingCharacters", "string", "Letters the PDF fonts do not have, written as ?", nil)
	slides := param("slides", "int", "Slides in the file", nil)
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(ToPDFFunctionID, metadata(pageParams, missing), d.make(toPDF)),
		workflow.NewFunction(ToDOCXFunctionID, metadata(pageParams), d.make(toDOCX)),
		workflow.NewFunction(ToPPTXFunctionID, metadata(nil, slides), d.make(toPPTX)),
	).Repeatable()
}

func param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

var pageParams = []workflow.ParameterSchema{
	param("pageSize", "string", "a4 or letter", "a4").OneOf("a4", "letter"),
	param("landscape", "bool", "Turn the page sideways", false),
	param("header", "string", "Text at the top of each page", nil),
}

func metadata(params []workflow.ParameterSchema, output ...workflow.ParameterSchema) workflow.FunctionMetadata {
	common := []workflow.ParameterSchema{
		param("markdown", "string", "The text, in Markdown. It is also a template: {{.client}}, {{range .items}}...{{end}}", nil),
		param("template", "string", "Object store key of a Markdown file, used when markdown is not set", nil),
		param("data", "map[string]any", "Values for the {{...}} parts. One that is missing fails the node", nil),
		param("output", "string", "Object store key to write the file to. When empty it is returned inline, up to 1 MiB", nil),
		param("title", "string", "Title in the file's properties (default the first heading)", nil),
		param("author", "string", "Author in the file's properties", nil),
		param("footer", "string", "Text at the bottom of each page", nil),
		param("pageNumbers", "bool", "Number the pages", true),
	}
	outputs := []workflow.ParameterSchema{
		param("file", "string", "Key the file was written to, when output is set", nil),
		param("contentBase64", "string", "The file as base64, when output is not set", nil),
		param("size", "int", "Size in bytes", nil),
	}
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: slices.Concat(common, params),
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: slices.Concat(outputs, output), Edges: []workflow.OutputEdgeMetadata{}},
	}
}

type documents struct {
	files *files.Store
}

// writer makes a file, and may add to the node's output
type writer func(blocks []document.Block, opts document.Options, out map[string]any) ([]byte, error)

func toPDF(blocks []document.Block, opts document.Options, out map[string]any) ([]byte, error) {
	data, missing, err := document.PDF(blocks, opts)
	out["missingCharacters"] = missing
	return data, err
}

func toDOCX(blocks []document.Block, opts document.Options, _ map[string]any) ([]byte, error) {
	return document.DOCX(blocks, opts)
}

func toPPTX(blocks []document.Block, opts document.Options, out map[string]any) ([]byte, error) {
	data, slides, err := document.PPTX(blocks, opts)
	out["slides"] = slides
	return data, err
}

func (d *documents) make(write writer) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		out, err := d.run(execInfo, write)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
}

func (d *documents) run(execInfo *workflow.ExecutionInfo, write writer) (map[string]any, error) {
	ctx, input := execInfo.Context(), execInfo.Input
	markdown, err := d.markdown(execInfo)
	if err != nil {
		return nil, err
	}
	blocks, err := document.Parse(markdown, func(name string) ([]byte, error) { return d.files.Get(ctx, name) })
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	data, err := write(blocks, document.Options{
		Title: input.GetStr("title"), Author: input.GetStr("author"),
		PageSize: input.GetStr("pageSize"), Landscape: boolInput(input, "landscape", false),
		Header: input.GetStr("header"), Footer: input.GetStr("footer"), Numbers: boolInput(input, "pageNumbers", true),
	}, out)
	if err != nil {
		return nil, err
	}
	out["size"] = len(data)
	key := input.GetStr("output")
	if key == "" {
		if len(data) > maxInlineBytes {
			return nil, ErrInlineTooLarge
		}
		out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
		return out, nil
	}
	out["file"], err = d.files.Put(ctx, key, data)
	return out, err
}

// markdown returns the text of the document with its data filled in
func (d *documents) markdown(execInfo *workflow.ExecutionInfo) (string, error) {
	input := execInfo.Input
	text := input.GetStr("markdown")
	if text == "" {
		key := input.GetStr("template")
		if key == "" {
			return "", ErrMarkdownRequired
		}
		data, err := d.files.Get(execInfo.Context(), key)
		if err != nil {
			return "", err
		}
		text = string(data)
	}
	data, err := dataInput(input.Get("data"))
	if err != nil {
		return "", err
	}
	return document.Fill(text, data)
}

func dataInput(v any) (map[string]any, error) {
	switch v := v.(type) {
	case nil:
		return nil, nil
	case map[string]any:
		return v, nil
	case string:
		if v == "" {
			return nil, nil
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(v), &out); err == nil {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%w, got %T", ErrBadData, v)
}

func boolInput(input *workflow.FunctionInput, key string, def bool) bool {
	switch v := input.Get(key).(type) {
	case bool:
		return v
	case string:
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

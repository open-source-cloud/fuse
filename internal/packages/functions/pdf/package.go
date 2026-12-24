// Package pdf reads, renders, splits and joins PDF files with the engine in internal/pdf. Files
// come from and go to the object store (ADR-0019) by key, or inline for small ones.
package pdf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the pdf package
const PackageID = "fuse/pkg/pdf"

// Function ids
const (
	InfoFunctionID         = "info"
	ToTextFunctionID       = "to-text"
	ToMarkdownFunctionID   = "to-markdown"
	ToImagesFunctionID     = "to-images"
	ExtractPagesFunctionID = "extract-pages"
	MergeFunctionID        = "merge"
)

// MaxInlineText is the longest text a function returns inside its result. Node outputs are
// journaled, so longer ones go to a file.
const MaxInlineText = 1 << 20

// ErrTextTooLong is returned when a text is too long to return inline
var ErrTextTooLong = errors.New("the text is longer than 1 MiB: set output to save it to a file, or read fewer pages")

type pdfPkg struct {
	files  *files.Store
	engine *pdfengine.Engine
}

// New creates the pdf package. store may be nil, then only inline content works.
func New(store *files.Store, engine *pdfengine.Engine) *workflow.Package {
	p := &pdfPkg{files: store, engine: engine}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(InfoFunctionID, infoMetadata(), p.info),
		workflow.NewFunction(ToTextFunctionID, toTextMetadata(), p.toText),
		workflow.NewFunction(ToMarkdownFunctionID, toMarkdownMetadata(), p.toMarkdown),
		workflow.NewFunction(ToImagesFunctionID, toImagesMetadata(), p.toImages),
		workflow.NewFunction(ExtractPagesFunctionID, extractPagesMetadata(), p.extractPages),
		workflow.NewFunction(MergeFunctionID, mergeMetadata(), p.merge),
	).Repeatable()
}

// Param builds a parameter schema
func Param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

// Metadata builds internal function metadata
func Metadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

// Inputs shared with the ocr package
var (
	FileParam        = Param("file", "string", "Object store key of the file, relative to files/ (e.g. invoices/12.pdf)", nil)
	ContentParam     = Param("contentBase64", "string", "Inline file as base64, used when file is not set", nil)
	PasswordParam    = Param("password", "string", "Password of an encrypted PDF. Map it from a credential", nil)
	PagesParam       = Param("pages", "string", "Pages to use, 1 based, e.g. 1-3,7 or 5- (default all)", nil)
	OutputParam      = Param("output", "string", "Object store key to write the text to. The result then has file, and no text or pages", nil)
	PageMarkersParam = Param("pageMarkers", "bool", "Write a line {N} and 48 dashes before each page, N from 0", false)
)

// Load reads the file a node was given.
func Load(ctx context.Context, store *files.Store, input *workflow.FunctionInput) ([]byte, error) {
	return store.Load(ctx, input.GetStr, files.Source{Key: "file", Base64: "contentBase64"})
}

// PagesInput reads the pages input. It may also be a number or a list of numbers, so that
// pagesWithoutText can be mapped to the pages of an ocr function. The engine turns a mapped list
// into text such as "[2 5]".
func PagesInput(input *workflow.FunctionInput) string {
	switch v := input.Get("pages").(type) {
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case []int, []any:
		return listPages(fmt.Sprint(v))
	}
	return listPages(input.GetStr("pages"))
}

func listPages(s string) string {
	s = strings.TrimSpace(s)
	if inner, ok := strings.CutPrefix(s, "["); ok {
		return strings.Join(strings.Fields(strings.TrimSuffix(inner, "]")), ",")
	}
	return s
}

// BoolInput reads a boolean input that may come as text.
func BoolInput(input *workflow.FunctionInput, key string) bool {
	switch v := input.Get(key).(type) {
	case bool:
		return v
	case string:
		b, err := strconv.ParseBool(v)
		return err == nil && b
	}
	return false
}

// PageText is the text of one page
type PageText struct {
	Page  int // 1 based
	Text  string
	Extra map[string]any
}

// pageSeparator marks the start of a page in a text (see PageMarkersParam).
const pageSeparator = "------------------------------------------------"

// TextResult adds the text of pages to out: inline under name with the list of pages, or in the
// file named by the output input.
func TextResult(
	ctx context.Context, store *files.Store, input *workflow.FunctionInput, name string, pages []PageText, out map[string]any,
) error {
	markers := BoolInput(input, PageMarkersParam.Name)
	var b strings.Builder
	list := make([]any, 0, len(pages))
	for _, p := range pages {
		if b.Len() > 0 && (markers || p.Text != "") {
			b.WriteString("\n\n")
		}
		if markers {
			fmt.Fprintf(&b, "{%d}%s\n\n", p.Page-1, pageSeparator)
		}
		b.WriteString(p.Text)
		item := map[string]any{"page": p.Page, name: p.Text}
		for k, v := range p.Extra {
			item[k] = v
		}
		list = append(list, item)
	}
	saved, err := SaveText(ctx, store, input, name, b.String(), out)
	if err == nil && !saved {
		out["pages"] = list
	}
	return err
}

// SaveText puts a text in out under name, or in the file named by the output input. It reports
// whether the text went to a file.
func SaveText(ctx context.Context, store *files.Store, input *workflow.FunctionInput, name, text string, out map[string]any) (bool, error) {
	out["size"] = len(text)
	key := input.GetStr(OutputParam.Name)
	if key == "" {
		if len(text) > MaxInlineText {
			return false, ErrTextTooLong
		}
		out[name] = text
		return false, nil
	}
	saved, err := store.Put(ctx, key, []byte(text))
	if err != nil {
		return false, err
	}
	out["file"] = saved
	return true, nil
}

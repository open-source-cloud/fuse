package pdf_test

import (
	"context"
	"encoding/base64"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var engine = pdfengine.New(pdfengine.Options{})

func newStore(t *testing.T, names ...string) *files.Store {
	t.Helper()
	store := files.New(objectstore.NewMemoryObjectStore())
	for _, name := range names {
		data, err := os.ReadFile("../../../pdf/testdata/" + name) //nolint:gosec // G304: names come from the tests
		require.NoError(t, err)
		_, err = store.Put(context.Background(), name, data)
		require.NoError(t, err)
	}
	return store
}

func run(t *testing.T, store *files.Store, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pdf.New(store, engine).Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func succeed(t *testing.T, store *files.Store, fn string, data map[string]any) map[string]any {
	t.Helper()
	out := run(t, store, fn, data)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

func TestInfo(t *testing.T) {
	store := newStore(t, "scan.pdf", "columns.pdf")

	scan := succeed(t, store, pdf.InfoFunctionID, map[string]any{"file": "scan.pdf"})
	text := succeed(t, store, pdf.InfoFunctionID, map[string]any{"file": "columns.pdf"})

	assert.Equal(t, 2, scan["pageCount"])
	assert.Equal(t, []int{1}, scan["pagesWithoutText"])
	assert.Equal(t, []int{}, scan["pagesWithImages"], "a scan is already in pagesWithoutText")
	assert.Equal(t, true, scan["needsOcr"])
	assert.Equal(t, false, text["needsOcr"])
	assert.Equal(t, "Gazette", text["metadata"].(map[string]string)["Title"])
}

func TestToMarkdown_Inline(t *testing.T) {
	out := succeed(t, newStore(t, "report.pdf"), pdf.ToMarkdownFunctionID, map[string]any{"file": "report.pdf", "pageMarkers": true})

	md := out["markdown"].(string)
	assert.True(t, strings.HasPrefix(md, "{0}"+strings.Repeat("-", 48)+"\n\n# Monthly Report\n"), md)
	pages := out["pages"].([]any)
	require.Len(t, pages, 1)
	page := pages[0].(map[string]any)
	assert.Equal(t, 1, page["page"])
	assert.True(t, strings.HasPrefix(page["markdown"].(string), "# Monthly Report"), "the marker is not part of the page")
	assert.NotContains(t, out, "file")
}

func TestToMarkdown_ToAFileKeepsTheTextOutOfTheResult(t *testing.T) {
	store := newStore(t, "report.pdf")

	out := succeed(t, store, pdf.ToMarkdownFunctionID, map[string]any{"file": "report.pdf", "output": "out/report.md"})

	assert.Equal(t, "out/report.md", out["file"])
	assert.NotContains(t, out, "markdown")
	assert.NotContains(t, out, "pages")
	saved, err := store.Get(context.Background(), "out/report.md")
	require.NoError(t, err)
	assert.Contains(t, string(saved), "## Open items")
	assert.Equal(t, len(saved), out["size"])
}

func TestToText_EncryptedInline(t *testing.T) {
	data, err := os.ReadFile("../../../pdf/testdata/encrypted.pdf")
	require.NoError(t, err)
	input := map[string]any{"contentBase64": base64.StdEncoding.EncodeToString(data)}

	denied := run(t, nil, pdf.ToTextFunctionID, input)
	input["password"] = "secret"
	out := succeed(t, nil, pdf.ToTextFunctionID, input)

	assert.Equal(t, workflow.FunctionError, denied.Status)
	assert.Contains(t, denied.Data["error"], "password")
	assert.Contains(t, out["text"], "Example Trading")
}

func TestToText_ByColumns(t *testing.T) {
	store := newStore(t, "columns.pdf")

	out := succeed(t, store, pdf.ToTextFunctionID, map[string]any{"file": "columns.pdf", "columns": true})

	text, _ := out["text"].(string)
	assert.True(t, strings.HasPrefix(text, "Official Gazette of the City of Example\nORDER No. 1 OF 22 DECEMBER 2026\n"), text)
	assert.Less(t, strings.Index(text, "ORDER No. 3"), strings.Index(text, "ORDER No. 4"))
}

func TestToImages(t *testing.T) {
	store := newStore(t, "report.pdf")

	out := succeed(t, store, pdf.ToImagesFunctionID, map[string]any{"file": "report.pdf", "dpi": 72, "prefix": "img"})

	require.Equal(t, 1, out["count"])
	image := out["images"].([]any)[0].(map[string]any)
	assert.Equal(t, "img/page-0001.png", image["file"])
	data, err := store.Get(context.Background(), "img/page-0001.png")
	require.NoError(t, err)
	decoded, err := png.Decode(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, image["width"], decoded.Bounds().Dx())
}

func TestMergeAndExtractPages(t *testing.T) {
	store := newStore(t, "report.pdf", "scan.pdf")

	merged := succeed(t, store, pdf.MergeFunctionID, map[string]any{"files": []any{"scan.pdf", "report.pdf"}, "output": "all.pdf"})
	last := succeed(t, store, pdf.ExtractPagesFunctionID, map[string]any{"file": "all.pdf", "pages": "3,1"})

	assert.Equal(t, 3, merged["pageCount"])
	assert.Equal(t, 2, last["pageCount"])
	text := succeed(t, nil, pdf.ToTextFunctionID, map[string]any{"contentBase64": last["contentBase64"], "pages": 1})
	assert.Contains(t, text["text"], "Monthly Report")
}

func TestInputErrors(t *testing.T) {
	store := newStore(t, "report.pdf")
	for name, tc := range map[string]struct {
		fn    string
		input map[string]any
		want  string
	}{
		"no file":          {pdf.ToTextFunctionID, map[string]any{}, "no file given"},
		"missing file":     {pdf.ToTextFunctionID, map[string]any{"file": "none.pdf"}, "not found"},
		"escaping key":     {pdf.ToTextFunctionID, map[string]any{"file": "../workflows/x"}, "invalid file key"},
		"page not there":   {pdf.ToTextFunctionID, map[string]any{"file": "report.pdf", "pages": "2"}, "has 1 pages"},
		"dpi":              {pdf.ToImagesFunctionID, map[string]any{"file": "report.pdf", "dpi": 5000}, "dpi must be"},
		"escaping prefix":  {pdf.ToImagesFunctionID, map[string]any{"file": "report.pdf", "prefix": "../x"}, "invalid file key"},
		"extract no pages": {pdf.ExtractPagesFunctionID, map[string]any{"file": "report.pdf"}, "pages must be"},
		"merge nothing":    {pdf.MergeFunctionID, map[string]any{}, "files is required"},
	} {
		t.Run(name, func(t *testing.T) {
			out := run(t, store, tc.fn, tc.input)
			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tc.want)
		})
	}
}

func TestPagesInput_AcceptsWhatMappingsProduce(t *testing.T) {
	for want, value := range map[string]any{"1-3": "1-3", "2": 2, "4": 4.0, "2,5": "[2 5]", "3,7": []any{3, 7}, "": nil} {
		input, err := workflow.NewFunctionInputWith(map[string]any{"pages": value})
		require.NoError(t, err)
		assert.Equal(t, want, pdf.PagesInput(input))
	}
}

func TestReadFunctions_BranchOnNeedsOcr(t *testing.T) {
	branches := map[string]string{}
	for _, fn := range pdf.New(newStore(t), engine).Functions {
		if fn.Metadata.Output.ConditionalOutput {
			branches[fn.ID] = fn.Metadata.Output.ConditionalOutputField
		}
	}

	assert.Equal(t, map[string]string{"info": "needsOcr", "to-text": "needsOcr", "to-markdown": "needsOcr"}, branches)
}

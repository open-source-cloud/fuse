package pdf

import (
	"context"
	"strings"

	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	withoutTextOutput = Param("pagesWithoutText", "[]int", "Pages that show something but have almost no text, such as scans", nil)
	withImagesOutput  = Param("pagesWithImages", "[]int", "Pages with text where images also cover 5% or more. Text inside the images is not read", nil)
	needsOCROutput    = Param("needsOcr", "bool", "True when some page read has no text. Use an ocr function for those", nil)
	pageCountOutput   = Param("pageCount", "int", "Pages in the file", nil)
	sizeOutput        = Param("size", "int", "Size of the text in bytes", nil)
	textFileOutput    = Param("file", "string", "Key the text was written to, when output is set", nil)
)

func infoMetadata() workflow.FunctionMetadata {
	return branchOnOCR(Metadata([]workflow.ParameterSchema{FileParam, ContentParam, PasswordParam}, []workflow.ParameterSchema{
		pageCountOutput, withoutTextOutput, withImagesOutput, needsOCROutput,
		Param("metadata", "map", "Document information: Title, Author, CreationDate and so on, when set", nil),
	}))
}

// branchOnOCR lets the edges that leave the node choose a path by needsOcr. The engine ignores the
// conditions of edges that leave any other function.
func branchOnOCR(m workflow.FunctionMetadata) workflow.FunctionMetadata {
	m.Output.ConditionalOutput = true
	m.Output.ConditionalOutputField = needsOCROutput.Name
	return m
}

func textParams() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{FileParam, ContentParam, PasswordParam, PagesParam, OutputParam, PageMarkersParam}
}

func toTextMetadata() workflow.FunctionMetadata {
	params := append(textParams(), Param("columns", "bool",
		"Read the columns of a page one after the other, by their position. Without it the text comes in the order the file stores it, which can have the right column first", false))
	return branchOnOCR(Metadata(params, []workflow.ParameterSchema{
		Param("text", "string", "The text of the pages", nil),
		Param("pages", "[]any", "Pages: page and text", nil),
		pageCountOutput, withoutTextOutput, withImagesOutput, needsOCROutput, sizeOutput, textFileOutput,
	}))
}

func toMarkdownMetadata() workflow.FunctionMetadata {
	return branchOnOCR(Metadata(textParams(), []workflow.ParameterSchema{
		Param("markdown", "string", "The pages as Markdown", nil),
		Param("pages", "[]any", "Pages: page and markdown", nil),
		pageCountOutput, withoutTextOutput, withImagesOutput, needsOCROutput, sizeOutput, textFileOutput,
	}))
}

func (p *pdfPkg) info(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	out := map[string]any{}
	err := p.read(execInfo, func(_ context.Context, doc *pdfengine.Document, pages []int) error {
		scans := newScanList()
		for _, page := range pages {
			text, err := doc.StoredText(page)
			if err != nil {
				return err
			}
			if err := scans.check(doc, page, text); err != nil {
				return err
			}
		}
		out["pageCount"] = doc.PageCount()
		out["metadata"] = doc.Metadata()
		scans.addTo(out)
		return nil
	})
	return result(out, err)
}

func (p *pdfPkg) toText(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	out := map[string]any{}
	columns := BoolInput(execInfo.Input, "columns")
	err := p.read(execInfo, func(ctx context.Context, doc *pdfengine.Document, pages []int) error {
		scans := newScanList()
		texts := make([]PageText, 0, len(pages))
		for _, page := range pages {
			text, err := pageText(doc, page, columns)
			if err != nil {
				return err
			}
			if err := scans.check(doc, page, text); err != nil {
				return err
			}
			texts = append(texts, PageText{Page: page + 1, Text: strings.TrimSpace(text)})
		}
		out["pageCount"] = doc.PageCount()
		scans.addTo(out)
		return TextResult(ctx, p.files, execInfo.Input, "text", texts, out)
	})
	return result(out, err)
}

func pageText(doc *pdfengine.Document, page int, columns bool) (string, error) {
	if !columns {
		return doc.Text(page)
	}
	layout, err := doc.Layout(page)
	if err != nil {
		return "", err
	}
	return layout.Text(), nil
}

func (p *pdfPkg) toMarkdown(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	out := map[string]any{}
	err := p.read(execInfo, func(ctx context.Context, doc *pdfengine.Document, pages []int) error {
		layouts := make([]*pdfengine.PageLayout, 0, len(pages))
		for _, page := range pages {
			layout, err := doc.Layout(page)
			if err != nil {
				return err
			}
			layouts = append(layouts, layout)
		}
		// Headings are found by comparing sizes with the body text of the whole selection.
		body := pdfengine.BodySize(layouts)
		scans := newScanList()
		texts := make([]PageText, 0, len(pages))
		for i, page := range pages {
			text := layouts[i].Markdown(body)
			if err := scans.check(doc, page, text); err != nil {
				return err
			}
			texts = append(texts, PageText{Page: page + 1, Text: text})
		}
		out["pageCount"] = doc.PageCount()
		scans.addTo(out)
		return TextResult(ctx, p.files, execInfo.Input, "markdown", texts, out)
	})
	return result(out, err)
}

// read opens the file of a node and runs fn with the pages it selects.
func (p *pdfPkg) read(execInfo *workflow.ExecutionInfo, fn func(context.Context, *pdfengine.Document, []int) error) error {
	input := execInfo.Input
	data, err := Load(execInfo.Context(), p.files, input)
	if err != nil {
		return err
	}
	return p.engine.Read(execInfo.Context(), data, input.GetStr("password"), func(ctx context.Context, doc *pdfengine.Document) error {
		pages, err := pdfengine.ParsePages(PagesInput(input), doc.PageCount())
		if err != nil {
			return err
		}
		return fn(ctx, doc, pages)
	})
}

func result(out map[string]any, err error) (workflow.FunctionResult, error) {
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(out), nil
}

// scanList collects the pages that need OCR, and the ones with text that may have more in images.
type scanList struct{ pages, images []int }

func newScanList() *scanList { return &scanList{pages: []int{}, images: []int{}} }

func (s *scanList) check(doc *pdfengine.Document, page int, text string) error {
	lacks, err := doc.LacksText(page, text)
	if err != nil {
		return err
	}
	if lacks {
		s.pages = append(s.pages, page+1)
		return nil
	}
	image, err := doc.HasLargeImage(page)
	if image {
		s.images = append(s.images, page+1)
	}
	return err
}

func (s *scanList) addTo(out map[string]any) {
	out["pagesWithoutText"] = s.pages
	out["pagesWithImages"] = s.images
	out["needsOcr"] = len(s.pages) > 0
}

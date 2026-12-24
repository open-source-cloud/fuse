package pdf

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"path"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultImageDPI = 150
	minDPI          = 36
	maxDPI          = 600
	maxImagePages   = 500
	maxMergeFiles   = 100
	maxInlineBytes  = 1 << 20
)

var (
	// ErrBadDPI is returned for a resolution out of range
	ErrBadDPI = fmt.Errorf("dpi must be between %d and %d", minDPI, maxDPI)
	// ErrTooManyPages is returned when to-images is asked for too many pages
	ErrTooManyPages = fmt.Errorf("at most %d pages can be rendered at once: set pages", maxImagePages)
	// ErrFilesRequired is returned when merge has no files
	ErrFilesRequired = errors.New("files is required: a list of object store keys")
	// ErrTooManyFiles is returned when merge has too many files
	ErrTooManyFiles = fmt.Errorf("at most %d files can be merged at once", maxMergeFiles)
	// ErrInlineTooLarge is returned when a PDF is too large to return inline
	ErrInlineTooLarge = errors.New("the PDF is larger than 1 MiB: set output to save it to a file")
)

var (
	pdfOutputParam = Param("output", "string", "Object store key to write the PDF to. When empty it is returned inline, up to 1 MiB", nil)
	pdfOutputs     = []workflow.ParameterSchema{
		Param("file", "string", "Key the PDF was written to, when output is set", nil),
		Param("contentBase64", "string", "The PDF as base64, when output is not set", nil),
		Param("pageCount", "int", "Pages in the new PDF", nil),
		Param("size", "int", "Size in bytes", nil),
	}
)

func toImagesMetadata() workflow.FunctionMetadata {
	return Metadata([]workflow.ParameterSchema{
		FileParam, ContentParam, PasswordParam, PagesParam,
		Param("dpi", "int", "Resolution, 36 to 600 (default 150). Lowered for very large pages", defaultImageDPI),
		Param("prefix", "string", "Where to save the images: <prefix>/page-0001.png (default pdf/<workflow>/<execution>)", nil),
	}, []workflow.ParameterSchema{
		Param("images", "[]any", "Images: page, file, width, height and dpi", nil),
		Param("count", "int", "Number of images", nil),
		pageCountOutput,
	})
}

func extractPagesMetadata() workflow.FunctionMetadata {
	pages := PagesParam
	pages.Required = true
	pages.Description = "Pages to keep, 1 based and in this order, e.g. 1-3,7 or 5-"
	return Metadata([]workflow.ParameterSchema{FileParam, ContentParam, PasswordParam, pages, pdfOutputParam}, pdfOutputs)
}

func mergeMetadata() workflow.FunctionMetadata {
	return Metadata([]workflow.ParameterSchema{
		{Name: "files", Type: "[]string", Required: true, Description: "Object store keys of the PDFs, in order (up to 100)"},
		pdfOutputParam,
	}, pdfOutputs)
}

// DPIInput reads the dpi input
func DPIInput(input *workflow.FunctionInput, def int) (int, error) {
	dpi := input.GetInt("dpi")
	if dpi == 0 {
		return def, nil
	}
	if dpi < minDPI || dpi > maxDPI {
		return 0, ErrBadDPI
	}
	return dpi, nil
}

func (p *pdfPkg) toImages(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	dpi, err := DPIInput(execInfo.Input, defaultImageDPI)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	prefix := execInfo.Input.GetStr("prefix")
	if prefix == "" {
		prefix = path.Join("pdf", execInfo.WorkflowID.String(), execInfo.ExecID.String())
	}
	if _, err := files.CleanKey(prefix); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	out := map[string]any{}
	err = p.read(execInfo, func(ctx context.Context, doc *pdfengine.Document, pages []int) error {
		if len(pages) > maxImagePages {
			return ErrTooManyPages
		}
		images := make([]any, 0, len(pages))
		for _, page := range pages {
			img, used, err := doc.Render(page, dpi)
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				return err
			}
			key, err := p.files.Put(ctx, fmt.Sprintf("%s/page-%04d.png", prefix, page+1), buf.Bytes())
			if err != nil {
				return err
			}
			images = append(images, map[string]any{
				"page": page + 1, "file": key, "width": img.Rect.Dx(), "height": img.Rect.Dy(), "dpi": used,
			})
		}
		out["images"], out["count"], out["pageCount"] = images, len(images), doc.PageCount()
		return nil
	})
	return result(out, err)
}

func (p *pdfPkg) extractPages(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	if PagesInput(input) == "" {
		return workflow.NewFunctionResultError(pdfengine.ErrBadPages)
	}
	data, err := Load(execInfo.Context(), p.files, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return p.assemble(execInfo, func(s *pdfengine.Session) ([]pdfengine.Part, error) {
		doc, err := s.Open(data, input.GetStr("password"))
		if err != nil {
			return nil, err
		}
		pages, err := pdfengine.ParsePages(PagesInput(input), doc.PageCount())
		return []pdfengine.Part{{Document: doc, Pages: pages}}, err
	})
}

func (p *pdfPkg) merge(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	keys, err := filesInput(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	contents := make([][]byte, len(keys))
	total := int64(0)
	for i, key := range keys {
		if contents[i], err = p.files.Get(execInfo.Context(), key); err != nil {
			return workflow.NewFunctionResultError(err)
		}
		if total += int64(len(contents[i])); total > files.DefaultMaxSize {
			return workflow.NewFunctionResultError(fmt.Errorf("%w: the files add up to more than %d bytes", files.ErrTooLarge, files.DefaultMaxSize))
		}
	}
	return p.assemble(execInfo, func(s *pdfengine.Session) ([]pdfengine.Part, error) {
		parts := make([]pdfengine.Part, len(contents))
		for i, data := range contents {
			doc, err := s.Open(data, "")
			if err != nil {
				return nil, fmt.Errorf("%s: %w", keys[i], err)
			}
			parts[i] = pdfengine.Part{Document: doc}
		}
		return parts, nil
	})
}

func filesInput(input *workflow.FunctionInput) ([]string, error) {
	var keys []string
	switch v := input.Get("files").(type) {
	case []string:
		keys = v
	case []any:
		for _, item := range v {
			key, ok := item.(string)
			if !ok {
				return nil, ErrFilesRequired
			}
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, ErrFilesRequired
	}
	if len(keys) > maxMergeFiles {
		return nil, ErrTooManyFiles
	}
	return keys, nil
}

// assemble builds a PDF from the parts that open returns and saves it, or returns it inline.
func (p *pdfPkg) assemble(execInfo *workflow.ExecutionInfo, open func(*pdfengine.Session) ([]pdfengine.Part, error)) (workflow.FunctionResult, error) {
	key := execInfo.Input.GetStr("output")
	limit := files.DefaultMaxSize
	if key == "" {
		limit = maxInlineBytes
	}
	var data []byte
	var count int
	err := p.engine.Do(execInfo.Context(), func(_ context.Context, s *pdfengine.Session) error {
		parts, err := open(s)
		if err != nil {
			return err
		}
		data, count, err = s.Assemble(parts, limit)
		return err
	})
	if errors.Is(err, pdfengine.ErrTooLarge) && key == "" {
		err = ErrInlineTooLarge
	}
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	out := map[string]any{"pageCount": count, "size": len(data)}
	if key == "" {
		out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
	if out["file"], err = p.files.Put(execInfo.Context(), key, data); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(out), nil
}

// Package ocr reads text from scanned PDFs and images: locally with the Tesseract command line
// program, or with the Datalab API. Results have the shape of the pdf package's functions, so a
// workflow can choose between them.
package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the ocr package
const PackageID = "fuse/pkg/ocr"

// Function ids
const (
	TesseractFunctionID      = "tesseract"
	DatalabFunctionID        = "datalab"
	DatalabExtractFunctionID = "datalab-extract"
)

const (
	// DefaultTimeout bounds one node (OCR_TIMEOUT)
	DefaultTimeout = 30 * time.Minute
	// DefaultMaxConcurrent caps the Tesseract processes running at the same time (OCR_MAX_CONCURRENT)
	DefaultMaxConcurrent = 2
	// DefaultTesseractPath is looked up in PATH (OCR_TESSERACT_PATH)
	DefaultTesseractPath = "tesseract"
	// DefaultDatalabBase is the Datalab API
	DefaultDatalabBase = "https://www.datalab.to/api/v1"
	defaultPollEvery   = 2 * time.Second
)

// ErrTimeout is returned when a node takes longer than the limit
var ErrTimeout = errors.New("OCR took longer than the limit (OCR_TIMEOUT)")

// Options configure the package. Files may be nil, and zero values mean the defaults.
type Options struct {
	Files         *files.Store
	Engine        *pdfengine.Engine
	TesseractPath string
	Timeout       time.Duration
	MaxConcurrent int
	HTTPClient    *http.Client
	DatalabBase   string
	// PollEvery is the first wait between two checks of a Datalab job. It grows up to ten times.
	PollEvery time.Duration
}

type ocrPkg struct {
	Options
	slots chan struct{}
}

// New creates the ocr package.
func New(opts Options) *workflow.Package {
	if opts.TesseractPath == "" {
		opts.TesseractPath = DefaultTesseractPath
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = DefaultMaxConcurrent
	}
	if opts.HTTPClient == nil {
		// Go repeats custom headers after a redirect, so following one could hand the API key to
		// another host.
		opts.HTTPClient = &http.Client{
			Timeout:       10 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if opts.DatalabBase == "" {
		opts.DatalabBase = DefaultDatalabBase
	}
	if opts.PollEvery <= 0 {
		opts.PollEvery = defaultPollEvery
	}
	o := &ocrPkg{Options: opts, slots: make(chan struct{}, opts.MaxConcurrent)}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(TesseractFunctionID, tesseractMetadata(), o.async(o.tesseract)),
		workflow.NewFunction(DatalabFunctionID, datalabMetadata(), o.async(o.datalab)),
		workflow.NewFunction(DatalabExtractFunctionID, datalabExtractMetadata(), o.async(o.datalabExtract)),
	).Resumable()
}

// async runs fn outside the workflow's worker, since OCR of a long file takes minutes, and
// delivers the result through Finish.
func (o *ocrPkg) async(fn func(context.Context, *workflow.ExecutionInfo) (map[string]any, error)) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeout(execInfo.Context(), o.Timeout)
			defer cancel()
			out, err := guarded(ctx, execInfo, fn)
			if err != nil && ctx.Err() != nil {
				err = ErrTimeout
			}
			if err != nil {
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
				return
			}
			execInfo.Finish(workflow.NewFunctionSuccessOutput(out))
		})
		return workflow.NewFunctionResultAsync(), nil
	}
}

// guarded turns a panic into an error: it runs in its own goroutine, where a panic would stop
// the engine.
func guarded(
	ctx context.Context, execInfo *workflow.ExecutionInfo,
	fn func(context.Context, *workflow.ExecutionInfo) (map[string]any, error),
) (out map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("ocr failed: %v", r)
		}
	}()
	return fn(ctx, execInfo)
}

// isPDF looks for the PDF header, which may come after some other bytes.
func isPDF(data []byte) bool {
	return bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-"))
}

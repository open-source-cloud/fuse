// Package higgsfield makes images, video and audio with the models of the Higgsfield API. Each
// generation is paid, so a node states the most it may cost, and a step that runs again gets the
// generation it already paid for.
package higgsfield

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the Higgsfield package
const PackageID = "fuse/pkg/higgsfield"

// Function ids
const (
	EstimateFunctionID = "estimate"
	GenerateFunctionID = "generate"
)

const (
	defaultBaseURL   = "https://api.higgsfield.ai"
	defaultPollEvery = 2 * time.Second
	defaultTimeout   = time.Hour
	callTimeout      = 10 * time.Minute // the largest file, on a slow connection
)

// Options configure the package. Files may be nil, and zero values mean the defaults.
type Options struct {
	Files      *files.Store
	HTTPClient *http.Client
	// BaseURL replaces the address of the API in tests.
	BaseURL string
	// PollEvery is the first wait between two looks at a generation. The next ones grow to five times it.
	PollEvery time.Duration
	// Timeout is how long a node waits for a generation.
	Timeout time.Duration
}

type higgsfieldPkg struct{ Options }

// New creates the Higgsfield package.
func New(opts Options) *workflow.Package {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: callTimeout}
	}
	if opts.BaseURL == "" {
		opts.BaseURL = defaultBaseURL
	}
	if opts.PollEvery <= 0 {
		opts.PollEvery = defaultPollEvery
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	h := &higgsfieldPkg{Options: opts}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(EstimateFunctionID, estimateMetadata(), h.async(h.estimate)),
		workflow.NewFunction(GenerateFunctionID, generateMetadata(), h.async(h.generate)),
	).Resumable()
}

func modelParams(extra ...workflow.ParameterSchema) []workflow.ParameterSchema {
	return append([]workflow.ParameterSchema{
		required("apiKey", "string", "Key id and key secret from console.higgsfield.ai, joined by a colon. Map it from a credential"),
		required("model", "string", "Endpoint ID of the model, from its page in https://docs.higgsfield.ai, such as meta/muse-image-2.0/text-to-image"),
		pdf.Param("prompt", "string", "What to make. It is sent as the parameter prompt", nil),
		pdf.Param("params", "map[string]any", `Other parameters of the model, from its page, such as {"aspect_ratio": "9:16"}`, nil),
		pdf.Param("files", "map[string]any", `Files the model works on: the parameter that takes the address, and a file key or a list of keys, such as {"image_urls": ["ads/product.png"]}. PNG, JPEG, WebP, GIF, WAV or MP4`, nil),
	}, extra...)
}

func estimateMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(modelParams(), []workflow.ParameterSchema{
		pdf.Param("usd", "float64", "Price of the generation in US dollars", nil),
	})
}

func generateMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(modelParams(
		required("maxUsd", "float64", "The most this generation may cost, in US dollars. The price is asked first, and nothing is made or charged when it is higher"),
		required("output", "string", "Key to write to, such as ads/scene-1. The extension comes from the file that was made, and several files get -1, -2 and so on"),
	), []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key of the first file", nil),
		pdf.Param("files", "[]string", "Keys of all files", nil),
		pdf.Param("usd", "float64", "Price in US dollars, as Higgsfield gave it before the generation", nil),
		pdf.Param("requestId", "string", "Higgsfield's id of the generation", nil),
	})
}

func required(name, typ, description string) workflow.ParameterSchema {
	p := pdf.Param(name, typ, description, nil)
	p.Required = true
	return p
}

// async runs fn outside the workflow's worker, since a video takes minutes.
func (h *higgsfieldPkg) async(fn func(context.Context, *workflow.ExecutionInfo) (map[string]any, error)) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeoutCause(execInfo.Context(), h.Timeout, errTimeout)
			defer cancel()
			out, err := fn(ctx, execInfo)
			if err != nil && errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
				err = context.Cause(ctx)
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

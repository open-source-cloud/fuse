// Package elevenlabs makes narration, music and sound effects with the ElevenLabs API, and saves
// them in the object store.
package elevenlabs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the ElevenLabs package
const PackageID = "fuse/pkg/elevenlabs"

// Function ids
const (
	SpeechFunctionID      = "speech"
	MusicFunctionID       = "music"
	SoundEffectFunctionID = "soundEffect"
	VoicesFunctionID      = "voices"
)

const (
	defaultBaseURL    = "https://api.elevenlabs.io"
	defaultRetryEvery = 2 * time.Second
	callTimeout       = 10 * time.Minute
	nodeTimeout       = 20 * time.Minute
)

// Options configure the package. Zero values mean the defaults.
type Options struct {
	Files      *files.Store
	HTTPClient *http.Client
	// BaseURL replaces the address of the API in tests.
	BaseURL string
	// RetryEvery is the first wait after ElevenLabs is busy. The next ones grow.
	RetryEvery time.Duration
}

type elevenLabsPkg struct{ Options }

// New creates the ElevenLabs package.
func New(opts Options) *workflow.Package {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: callTimeout}
	}
	if opts.BaseURL == "" {
		opts.BaseURL = defaultBaseURL
	}
	if opts.RetryEvery <= 0 {
		opts.RetryEvery = defaultRetryEvery
	}
	// A redirect would take the key to another address.
	client := *opts.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	opts.HTTPClient = &client
	e := &elevenLabsPkg{Options: opts}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(SpeechFunctionID, speechMetadata(), e.async(e.speech)),
		workflow.NewFunction(MusicFunctionID, musicMetadata(), e.async(e.music)),
		workflow.NewFunction(SoundEffectFunctionID, soundEffectMetadata(), e.async(e.soundEffect)),
		workflow.NewFunction(VoicesFunctionID, voicesMetadata(), e.async(e.voices)),
	).Resumable()
}

// Inputs that more than one function has
var (
	apiKeyParam = required("apiKey", "API key from the ElevenLabs settings. Map it from a credential")
	paramsParam = pdf.Param("params", apikit.TypeMap, `Other fields of the request, with the names of the ElevenLabs API, such as {"seed": 7}`, nil)
	outputParam = required("output", "Key to write to")
)

// Outputs that the functions that make audio have
var audioOutput = []workflow.ParameterSchema{
	pdf.Param("file", apikit.TypeString, "Key of the audio", nil),
	pdf.Param("credits", apikit.TypeInt, "What ElevenLabs charged, when it says so", nil),
	pdf.Param("requestId", apikit.TypeString, "ElevenLabs' id of the request", nil),
}

func speechMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		apiKeyParam,
		required("text", "What to say. The v3 and v4 models follow directions in brackets, such as [whispers]"),
		required("voice", "ID of the voice. The function voices lists them"),
		pdf.Param("model", apikit.TypeString, "ID of the model", defaultSpeechModel),
		pdf.Param("maxCharacters", apikit.TypeInt, "A longer text fails before anything is made or charged. Up to 10000", defaultMaxCharacters),
		pdf.Param("captionLength", apikit.TypeInt, "Characters in each caption, at most. 1 gives one caption for each word", defaultCaptionLength),
		paramsParam,
		withDescription(outputParam, "Key to write to. It ends with .mp3 or .wav. ElevenLabs gives .wav to the Pro plan and up"),
	}, append([]workflow.ParameterSchema{
		pdf.Param("duration", apikit.TypeFloat, "Seconds until the last word ends", nil),
		pdf.Param("captions", "[]map[string]any", "What is said and when, as start, end and text. It fits the input captions of media/render", nil),
	}, audioOutput...))
}

func musicMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		apiKeyParam,
		pdf.Param("prompt", apikit.TypeString, "The music to make: style, instruments, mood and beats per minute. Needed unless params has a composition_plan", nil),
		pdf.Param("duration", apikit.TypeFloat, "Seconds, 3 to 600. Without it, the model chooses", nil),
		pdf.Param("instrumental", apikit.TypeBool, "Makes music without singing", true),
		pdf.Param("model", apikit.TypeString, "ID of the model", defaultMusicModel),
		paramsParam,
		withDescription(outputParam, "Key to write to. It ends with .mp3"),
	}, audioOutput)
}

func soundEffectMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		apiKeyParam,
		required("prompt", "The sound to make, such as: heavy door closing in an empty hall"),
		pdf.Param("duration", apikit.TypeFloat, "Seconds, 0.5 to 30. Without it, the model chooses", nil),
		pdf.Param("loop", apikit.TypeBool, "Makes a sound that can repeat without a gap", false),
		pdf.Param("model", apikit.TypeString, "ID of the model", defaultEffectModel),
		paramsParam,
		withDescription(outputParam, "Key to write to. It ends with .mp3 or .wav. ElevenLabs gives .wav to the Pro plan and up"),
	}, audioOutput)
}

func voicesMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		apiKeyParam,
		pdf.Param("search", apikit.TypeString, "Words in the name, the description or the labels", nil),
		pdf.Param("language", apikit.TypeString, "Language of the voice, such as pt", nil),
		pdf.Param("limit", apikit.TypeInt, "Up to 100", defaultVoices),
	}, []workflow.ParameterSchema{
		pdf.Param("voices", "[]map[string]any", "The voices of the account, with id, name, category, description, labels and previewUrl", nil),
	})
}

func required(name, description string) workflow.ParameterSchema {
	p := pdf.Param(name, apikit.TypeString, description, nil)
	p.Required = true
	return p
}

func withDescription(p workflow.ParameterSchema, description string) workflow.ParameterSchema {
	p.Description = description
	return p
}

// async runs fn outside the workflow's worker, since audio takes from seconds to minutes.
func (e *elevenLabsPkg) async(fn func(context.Context, *workflow.FunctionInput) (map[string]any, error)) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeoutCause(execInfo.Context(), nodeTimeout, errTimeout)
			defer cancel()
			out, err := fn(ctx, execInfo.Input)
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

func (e *elevenLabsPkg) newClient(input *workflow.FunctionInput) (*client, error) {
	key := strings.TrimSpace(input.GetStr("apiKey"))
	if key == "" {
		return nil, errKey
	}
	return &client{elevenLabsPkg: e, apiKey: key}, nil
}

// Package media edits video, audio and images with the FFmpeg command line programs. Workflows
// give scenes, sizes and volumes, never FFmpeg arguments. Files come from and go to the object
// store by key (ADR-0019).
package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the media package
const PackageID = "fuse/pkg/media"

// Function ids
const (
	InfoFunctionID    = "info"
	RenderFunctionID  = "render"
	AudioFunctionID   = "audio"
	FrameFunctionID   = "frame"
	ImageFunctionID   = "image"
	AnimateFunctionID = "animate"
)

// Defaults of Options
const (
	DefaultFFmpegPath    = "ffmpeg"
	DefaultFFprobePath   = "ffprobe"
	DefaultTimeout       = 30 * time.Minute
	DefaultMaxConcurrent = 1
	DefaultThreads       = 2
	DefaultMaxMemoryMB   = 1024
	DefaultMaxDiskMB     = 4096
	DefaultMaxDuration   = 10 * time.Minute
	DefaultBrowserTabs   = 2
)

// ErrTimeout is returned when a node takes longer than the limit
var ErrTimeout = errors.New("the media work took longer than the limit (MEDIA_TIMEOUT)")

// Options configure the package. Files may be nil, and zero values mean the defaults.
type Options struct {
	Files       *files.Store
	FFmpegPath  string
	FFprobePath string
	// Timeout bounds the work of one node, without the wait for its turn.
	Timeout time.Duration
	// MaxConcurrent caps the nodes working at the same time.
	MaxConcurrent int
	// Threads is how many threads encode a video.
	Threads int
	// MaxMemoryMB caps the memory of FFmpeg. It works on Linux only.
	MaxMemoryMB int
	// MaxDiskMB caps the temporary files of one node.
	MaxDiskMB int
	// MaxDuration is the longest video or audio a node makes.
	MaxDuration time.Duration
	// BrowserURL is the DevTools address of the Chromium that draws animated pages. Without it,
	// the animate function says what is missing.
	BrowserURL string
	// BrowserToken is sent to BrowserURL as a bearer token, for hosted browsers.
	BrowserToken string
	// BrowserTabs is how many tabs draw one video.
	BrowserTabs int
	// BrowserPath is a Chromium on this machine, started for each video. BrowserURL comes first.
	BrowserPath string
	// BrowserNoSandbox starts it without its sandbox, for containers that do not allow one.
	BrowserNoSandbox bool
	// WorkerURL is a worker that does the work of every function instead of this machine.
	WorkerURL string
	// WorkerToken is sent to WorkerURL as a bearer token.
	WorkerToken string
	// HTTPClient gets fonts from Google Fonts. The default is http.DefaultClient.
	HTTPClient *http.Client
}

type mediaPkg struct {
	Options
	slots  chan struct{}
	remote *remoteWorker // nil when this machine does the work
}

type mediaFunc func(context.Context, *job, *workflow.FunctionInput) (map[string]any, error)

// functions is what each function does, for the package and for a worker.
var functions = map[string]mediaFunc{
	InfoFunctionID:    info,
	RenderFunctionID:  render,
	AudioFunctionID:   audio,
	FrameFunctionID:   frame,
	ImageFunctionID:   makeImage,
	AnimateFunctionID: animate,
}

// New creates the media package.
func New(opts Options) *workflow.Package {
	m := newMediaPkg(opts)
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(InfoFunctionID, infoMetadata(), m.async(InfoFunctionID)),
		workflow.NewFunction(RenderFunctionID, renderMetadata(), m.async(RenderFunctionID)),
		workflow.NewFunction(AudioFunctionID, audioMetadata(), m.async(AudioFunctionID)),
		workflow.NewFunction(FrameFunctionID, frameMetadata(), m.async(FrameFunctionID)),
		workflow.NewFunction(ImageFunctionID, imageMetadata(), m.async(ImageFunctionID)),
		workflow.NewFunction(AnimateFunctionID, animateMetadata(), m.async(AnimateFunctionID)),
	).Resumable()
}

func newMediaPkg(opts Options) *mediaPkg {
	setDefault(&opts.FFmpegPath, DefaultFFmpegPath)
	setDefault(&opts.FFprobePath, DefaultFFprobePath)
	setDefault(&opts.Timeout, DefaultTimeout)
	setDefault(&opts.MaxConcurrent, DefaultMaxConcurrent)
	setDefault(&opts.Threads, DefaultThreads)
	setDefault(&opts.MaxMemoryMB, DefaultMaxMemoryMB)
	setDefault(&opts.MaxDiskMB, DefaultMaxDiskMB)
	setDefault(&opts.MaxDuration, DefaultMaxDuration)
	setDefault(&opts.BrowserTabs, DefaultBrowserTabs)
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	m := &mediaPkg{Options: opts, slots: make(chan struct{}, opts.MaxConcurrent)}
	if opts.WorkerURL != "" {
		m.remote = newRemoteWorker(opts.WorkerURL, opts.WorkerToken)
	}
	return m
}

// setDefault replaces an empty or negative setting.
func setDefault[T string | int | time.Duration](v *T, def T) {
	var zero T
	if *v <= zero {
		*v = def
	}
}

// async runs a function outside the workflow's worker, since a video takes minutes, and delivers
// the result through Finish.
func (m *mediaPkg) async(function string) workflow.Function {
	run := func(execInfo *workflow.ExecutionInfo) (map[string]any, error) {
		if m.remote != nil {
			return m.remote.work(execInfo.Context(), function, execInfo)
		}
		return m.work(execInfo.Context(), execInfo.Input, functions[function])
	}
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		transport.Go(execInfo, func() {
			out, err := run(execInfo)
			if err != nil {
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
				return
			}
			execInfo.Finish(workflow.NewFunctionSuccessOutput(out))
		})
		return workflow.NewFunctionResultAsync(), nil
	}
}

// work waits for a turn and runs fn with a folder of its own, which is deleted at the end.
func (m *mediaPkg) work(ctx context.Context, input *workflow.FunctionInput, fn mediaFunc) (out map[string]any, err error) {
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeoutCause(ctx, m.Timeout, ErrTimeout)
	defer cancel()
	j, err := m.newJob()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, j.close()) }()
	out, err = fn(ctx, j, input)
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// itemError names the item of a list an error is about.
func itemError(list string, i int, err error) error {
	return fmt.Errorf("%s[%d]: %w", list, i, err)
}

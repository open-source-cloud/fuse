package di

import (
	"context"
	"errors"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
)

// ErrSharedFiles is returned for a media worker that the engine could not share files with
var ErrSharedFiles = errors.New("the worker and the engine need the same files: set OBJECT_STORE_DRIVER to s3 or filesystem, as in the engine")

func mediaOptions(c config.MediaConfig) media.Options {
	return media.Options{
		FFmpegPath:       c.FFmpegPath,
		FFprobePath:      c.FFprobePath,
		Timeout:          c.Timeout,
		MaxConcurrent:    c.MaxConcurrent,
		Threads:          c.Threads,
		MaxMemoryMB:      c.MaxMemoryMB,
		MaxDiskMB:        c.MaxDiskMB,
		MaxDuration:      c.MaxDuration,
		BrowserURL:       c.BrowserURL,
		BrowserToken:     c.BrowserToken,
		BrowserTabs:      c.BrowserTabs,
		BrowserPath:      c.BrowserPath,
		BrowserNoSandbox: !c.BrowserSandbox,
		WorkerURL:        c.WorkerURL,
		WorkerToken:      c.WorkerToken,
	}
}

// NewMediaWorker returns the handler of "fuse media-worker". It needs the object store of the
// engine, and no database. The work stops when ctx ends.
func NewMediaWorker(ctx context.Context, cfg *config.Config) (http.Handler, error) {
	if cfg.ObjectStore.Driver != "s3" && cfg.ObjectStore.Driver != "filesystem" {
		return nil, ErrSharedFiles
	}
	objects, err := provideObjectStore(cfg)
	if err != nil {
		return nil, err
	}
	opts := mediaOptions(cfg.Media)
	opts.Files = files.New(objects).
		WithMaxSize(int64(cfg.Files.MaxSizeMB) << 20).
		WithMaxStreamSize(int64(cfg.Files.MaxStreamSizeMB) << 20)
	return media.NewWorker(ctx, opts, cfg.Media.WorkerToken)
}

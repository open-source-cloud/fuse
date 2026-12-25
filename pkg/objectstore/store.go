// Package objectstore defines the interface and implementations for pluggable
// object storage backends used to persist workflow data payloads.
package objectstore

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"path"
	"strings"
	"time"
)

var (
	// ErrObjectNotFound is returned when a requested object does not exist.
	ErrObjectNotFound = errors.New("object not found")
	// ErrInvalidPrefix is returned by DeletePrefix when the prefix does not name one folder.
	ErrInvalidPrefix = errors.New("invalid object prefix")
)

// Sizer is implemented by stores that can report an object's size without reading it, so
// callers can refuse oversized objects before loading them into memory.
type Sizer interface {
	// Size returns the object's size in bytes, or ErrObjectNotFound.
	Size(ctx context.Context, key string) (int64, error)
}

// FolderLister is implemented by stores that can list what they hold, so a cleanup can find objects
// that nothing points at.
type FolderLister interface {
	// Folders goes through the names of the folders directly under prefix, which ends in "/".
	// It stops after the first error.
	Folders(ctx context.Context, prefix string) iter.Seq2[string, error]
	// LastModified returns when an object under prefix was last written, the newest of all, or
	// ErrObjectNotFound when there is none.
	LastModified(ctx context.Context, prefix string) (time.Time, error)
}

// ObjectStore is the interface for storing and retrieving binary data payloads
// keyed by a hierarchical string path (e.g., "workflows/{id}/journal/1/input.json").
//
// Implementations:
//   - MemoryObjectStore: in-memory map for dev/test
//   - FilesystemObjectStore: disk-based for shared volumes (NFS, EFS, K8s PVCs)
//   - S3ObjectStore: S3-compatible for production (AWS S3, MinIO, LocalStack)
type ObjectStore interface {
	// Put stores data under the given key, overwriting any existing value.
	Put(ctx context.Context, key string, data []byte) error

	// Get retrieves the data stored under the given key.
	// Returns ErrObjectNotFound if the key does not exist.
	Get(ctx context.Context, key string) ([]byte, error)

	// Delete removes the object at the given key.
	// Returns nil if the key does not exist (idempotent).
	Delete(ctx context.Context, key string) error

	// DeletePrefix removes every object whose key starts with prefix, which must name a folder:
	// it ends in "/", so "workflows/1/" does not match "workflows/10/".
	// Returns nil if there is none (idempotent).
	DeletePrefix(ctx context.Context, prefix string) error

	// Exists checks whether an object exists at the given key.
	Exists(ctx context.Context, key string) (bool, error)
}

// checkPrefix refuses a prefix that could reach more than the folder it names, such as "/" or
// one with an empty or ".." segment.
func checkPrefix(prefix string) error {
	folder, ok := strings.CutSuffix(prefix, "/")
	if !ok || folder == "" || folder == "." || strings.HasPrefix(folder, "/") ||
		folder == ".." || strings.HasPrefix(folder, "../") || path.Clean(folder) != folder {
		return fmt.Errorf("%w: %q", ErrInvalidPrefix, prefix)
	}
	return nil
}

package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"time"
)

// FilesystemObjectStore stores objects as files on disk. The key becomes a
// relative file path under the configured base directory.
//
// Multiple FUSE instances can share this store by mounting the same volume
// (NFS, AWS EFS, GlusterFS, or a K8s PersistentVolumeClaim with ReadWriteMany).
//
// Writes are atomic: data is written to a temporary file in the same directory,
// then renamed to the target path. This prevents partial reads. File locking is
// not needed because the HA claim pattern guarantees a single writer per object.
type FilesystemObjectStore struct {
	basePath string
}

// NewFilesystemObjectStore creates a filesystem-backed object store rooted at basePath.
// The base directory is created if it does not exist.
func NewFilesystemObjectStore(basePath string) (*FilesystemObjectStore, error) {
	if err := os.MkdirAll(basePath, 0o750); err != nil {
		return nil, fmt.Errorf("objectstore/filesystem: create base path %q: %w", basePath, err)
	}
	return &FilesystemObjectStore{basePath: basePath}, nil
}

func (f *FilesystemObjectStore) fullPath(key string) string {
	return filepath.Join(f.basePath, filepath.FromSlash(key))
}

// Put stores data as a file on disk using atomic write (temp file + rename).
func (f *FilesystemObjectStore) Put(_ context.Context, key string, data []byte) error {
	target := f.fullPath(key)
	dir := filepath.Dir(target)

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("objectstore/filesystem: mkdir %q: %w", dir, err)
	}

	// Atomic write: temp file + rename
	tmp, err := os.CreateTemp(dir, ".fuse-obj-*")
	if err != nil {
		return fmt.Errorf("objectstore/filesystem: create temp file: %w", err)
	}
	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("objectstore/filesystem: write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("objectstore/filesystem: close temp file: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("objectstore/filesystem: rename %q -> %q: %w", tmpName, target, err)
	}
	return nil
}

// Get reads a file from disk by key.
func (f *FilesystemObjectStore) Get(_ context.Context, key string) ([]byte, error) {
	data, err := os.ReadFile(f.fullPath(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrObjectNotFound
		}
		return nil, fmt.Errorf("objectstore/filesystem: read %q: %w", key, err)
	}
	return data, nil
}

// Size returns the file's size in bytes.
func (f *FilesystemObjectStore) Size(_ context.Context, key string) (int64, error) {
	info, err := os.Stat(f.fullPath(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, ErrObjectNotFound
		}
		return 0, fmt.Errorf("objectstore/filesystem: stat %q: %w", key, err)
	}
	return info.Size(), nil
}

// Delete removes a file from disk by key. Idempotent if the file does not exist.
func (f *FilesystemObjectStore) Delete(_ context.Context, key string) error {
	err := os.Remove(f.fullPath(key))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("objectstore/filesystem: delete %q: %w", key, err)
	}
	return nil
}

// DeletePrefix removes the folder with everything in it.
func (f *FilesystemObjectStore) DeletePrefix(_ context.Context, prefix string) error {
	if err := checkPrefix(prefix); err != nil {
		return err
	}
	if err := os.RemoveAll(f.fullPath(prefix)); err != nil {
		return fmt.Errorf("objectstore/filesystem: delete prefix %q: %w", prefix, err)
	}
	return nil
}

// Exists checks whether a file exists on disk for the given key.
func (f *FilesystemObjectStore) Exists(_ context.Context, key string) (bool, error) {
	_, err := os.Stat(f.fullPath(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("objectstore/filesystem: stat %q: %w", key, err)
	}
	return true, nil
}

// Folders goes through the names of the folders under prefix.
func (f *FilesystemObjectStore) Folders(_ context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield("", err)
			return
		}
		entries, err := os.ReadDir(f.fullPath(prefix))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				yield("", fmt.Errorf("objectstore/filesystem: list %q: %w", prefix, err))
			}
			return
		}
		for _, entry := range entries {
			if entry.IsDir() && !yield(entry.Name(), nil) {
				return
			}
		}
	}
}

// LastModified returns the time of the newest file under prefix.
func (f *FilesystemObjectStore) LastModified(_ context.Context, prefix string) (time.Time, error) {
	if err := checkPrefix(prefix); err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	err := filepath.WalkDir(f.fullPath(prefix), func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, fmt.Errorf("objectstore/filesystem: list %q: %w", prefix, err)
	}
	if newest.IsZero() {
		return time.Time{}, ErrObjectNotFound
	}
	return newest, nil
}

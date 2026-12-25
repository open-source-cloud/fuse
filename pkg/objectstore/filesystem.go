package objectstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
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

// open returns the base directory as an os.Root and the key as a path inside it. The root refuses
// a path that leaves the base directory, through ".." or a symbolic link. It is opened on each call,
// so a volume mounted again later still works.
func (f *FilesystemObjectStore) open(key string) (*os.Root, string, error) {
	root, err := os.OpenRoot(f.basePath)
	if err != nil {
		return nil, "", fmt.Errorf("objectstore/filesystem: open base path %q: %w", f.basePath, err)
	}
	return root, filepath.Join(".", filepath.FromSlash(key)), nil
}

// Put stores data as a file on disk using atomic write (temp file + rename).
func (f *FilesystemObjectStore) Put(ctx context.Context, key string, data []byte) error {
	return f.PutStream(ctx, key, bytes.NewReader(data))
}

// PutStream writes what r returns to a temporary file and renames it when r is done.
func (f *FilesystemObjectStore) PutStream(_ context.Context, key string, r io.Reader) error {
	root, target, err := f.open(key)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	dir := filepath.Dir(target)
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("objectstore/filesystem: mkdir %q: %w", dir, err)
	}

	// Atomic write: temp file + rename
	tmpName := filepath.Join(dir, ".fuse-obj-"+rand.Text())
	if err := writeNew(root, tmpName, r); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("objectstore/filesystem: write temp file: %w", err)
	}
	if err := root.Rename(tmpName, target); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("objectstore/filesystem: rename %q -> %q: %w", tmpName, target, err)
	}
	return nil
}

func writeNew(root *os.Root, name string, r io.Reader) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, r); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// Open reads a file from the byte at offset on.
func (f *FilesystemObjectStore) Open(_ context.Context, key string, offset int64) (io.ReadCloser, error) {
	root, target, err := f.open(key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrObjectNotFound
		}
		return nil, fmt.Errorf("objectstore/filesystem: open %q: %w", key, err)
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("objectstore/filesystem: seek %q: %w", key, err)
	}
	return file, nil
}

// Get reads a file from disk by key.
func (f *FilesystemObjectStore) Get(_ context.Context, key string) ([]byte, error) {
	root, path, err := f.open(key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	data, err := root.ReadFile(path)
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
	root, path, err := f.open(key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(path)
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
	root, path, err := f.open(key)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := root.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("objectstore/filesystem: delete %q: %w", key, err)
	}
	return nil
}

// DeletePrefix removes the folder with everything in it.
func (f *FilesystemObjectStore) DeletePrefix(_ context.Context, prefix string) error {
	if err := checkPrefix(prefix); err != nil {
		return err
	}
	root, path, err := f.open(prefix)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := root.RemoveAll(path); err != nil {
		return fmt.Errorf("objectstore/filesystem: delete prefix %q: %w", prefix, err)
	}
	return nil
}

// Exists checks whether a file exists on disk for the given key.
func (f *FilesystemObjectStore) Exists(_ context.Context, key string) (bool, error) {
	root, path, err := f.open(key)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()

	if _, err := root.Stat(path); err != nil {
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
		root, path, err := f.open(prefix)
		if err != nil {
			yield("", err)
			return
		}
		defer func() { _ = root.Close() }()

		entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(path))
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
	root, path, err := f.open(prefix)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = root.Close() }()

	var newest time.Time
	err = fs.WalkDir(root.FS(), filepath.ToSlash(path), func(_ string, entry fs.DirEntry, err error) error {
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

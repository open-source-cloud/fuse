// Package files lets package functions read and write user files in the object store (ADR-0019),
// so large files are passed between nodes by key instead of inline in node payloads.
//
// Every key a function receives is relative to the "files/" namespace of the object store. Keys
// cannot climb out of it, so a node can never read or overwrite engine data such as journals and
// snapshots under "workflows/".
package files

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// Namespace is the object store prefix that holds user files
const Namespace = "files/"

var (
	// ErrInvalidKey is returned for an empty, absolute or escaping key
	ErrInvalidKey = errors.New("invalid file key: use a relative path such as invoices/2026/12.xlsx")
	// ErrNoStore is returned when a key is used but no object store is configured
	ErrNoStore = errors.New("no object store is configured for file keys")
	// ErrNotFound is returned when a key has no file
	ErrNotFound = errors.New("file not found")
)

// Store reads and writes user files. A nil *Store or one without an object store only supports
// inline content.
type Store struct {
	objects objectstore.ObjectStore
}

// New returns a Store over the object store. objects may be nil.
func New(objects objectstore.ObjectStore) *Store {
	return &Store{objects: objects}
}

// CleanKey validates a user key and returns it in canonical form (no leading "./", no "//").
func CleanKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return "", ErrInvalidKey
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." {
			return "", ErrInvalidKey
		}
	}
	cleaned := path.Clean(key)
	if cleaned == "." {
		return "", ErrInvalidKey
	}
	return cleaned, nil
}

// Get returns the file stored under the user key.
func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	cleaned, err := CleanKey(key)
	if err != nil {
		return nil, err
	}
	if s == nil || s.objects == nil {
		return nil, ErrNoStore
	}
	data, err := s.objects.Get(ctx, Namespace+cleaned)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, cleaned)
	}
	return data, err
}

// Exists reports whether a file is stored under the user key.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	cleaned, err := CleanKey(key)
	if err != nil {
		return false, err
	}
	if s == nil || s.objects == nil {
		return false, ErrNoStore
	}
	return s.objects.Exists(ctx, Namespace+cleaned)
}

// Put stores data under the user key and returns the cleaned key.
func (s *Store) Put(ctx context.Context, key string, data []byte) (string, error) {
	cleaned, err := CleanKey(key)
	if err != nil {
		return "", err
	}
	if s == nil || s.objects == nil {
		return "", ErrNoStore
	}
	return cleaned, s.objects.Put(ctx, Namespace+cleaned, data)
}

// Source names the inputs a function reads a file from: an object store key, inline text, or
// inline base64 for binary files. Empty names are not offered by that function.
type Source struct {
	Key    string
	Text   string
	Base64 string
}

// ErrNoSource is returned when none of the file inputs is set
var ErrNoSource = errors.New("no file given: set a file key or inline content")

// Load reads a file from the first input that is set, in the order key, text, base64.
func (s *Store) Load(ctx context.Context, get func(string) string, src Source) ([]byte, error) {
	if src.Key != "" {
		if key := get(src.Key); key != "" {
			return s.Get(ctx, key)
		}
	}
	if src.Text != "" {
		if text := get(src.Text); text != "" {
			return []byte(text), nil
		}
	}
	if src.Base64 != "" {
		if encoded := get(src.Base64); encoded != "" {
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("decode %s: %w", src.Base64, err)
			}
			return data, nil
		}
	}
	return nil, ErrNoSource
}

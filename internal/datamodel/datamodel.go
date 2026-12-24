// Package datamodel holds data models: named, versioned JSON Schemas that describe the objects a
// workflow moves around (ADR-0060). It checks schemas when they are saved, validates data against
// them and shapes flat rows, such as a SQL result, into the objects they describe.
package datamodel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// maxSchemaBytes caps one schema document.
	maxSchemaBytes = 1 << 20
	// maxTextLength is how much of a schema's title and description lists show.
	maxTextLength = 500
	maxIDLength   = 128
)

var (
	// ErrNotFound is returned when a model, or the version asked for, does not exist.
	ErrNotFound = errors.New("data model not found")
	// ErrInvalidReference is returned for a malformed model name or version.
	ErrInvalidReference = errors.New("invalid data model reference")
	// ErrInvalidSchema is returned for a document that is not a usable JSON Schema.
	ErrInvalidSchema = errors.New("invalid JSON Schema")
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.\-]*$`)

// Model is one version of a data model. Versions never change once saved.
type Model struct {
	ID          string
	Version     int
	Title       string
	Description string
	CreatedAt   time.Time
	// Schema is the JSON Schema document as it was saved. Lists leave it empty.
	Schema json.RawMessage
}

// Reference names a model, and one of its versions when Version is not 0.
type Reference struct {
	ID      string
	Version int
}

// ParseReference reads "customer" (the latest version) or "customer@2".
func ParseReference(s string) (Reference, error) {
	id, version, pinned := strings.Cut(strings.TrimSpace(s), "@")
	ref := Reference{ID: id}
	if len(id) > maxIDLength || !idPattern.MatchString(id) {
		return ref, fmt.Errorf("%w %q: a name has up to %d lower case letters, digits, \"-\", \"_\" and \".\"", ErrInvalidReference, s, maxIDLength)
	}
	if pinned {
		n, err := strconv.ParseInt(version, 10, 32)
		if err != nil || n < 1 {
			return ref, fmt.Errorf("%w %q: the version after @ must be a number from 1", ErrInvalidReference, s)
		}
		ref.Version = int(n)
	}
	return ref, nil
}

func (r Reference) String() string {
	if r.Version == 0 {
		return r.ID
	}
	return r.ID + "@" + strconv.Itoa(r.Version)
}

// New checks a schema document and returns it as an unsaved model. The title and description come
// from the document.
func New(id string, schema json.RawMessage) (*Model, error) {
	ref, err := ParseReference(id)
	if err != nil {
		return nil, err
	}
	if ref.Version != 0 {
		return nil, fmt.Errorf("%w %q: a save always makes the next version, so leave @%d out", ErrInvalidReference, id, ref.Version)
	}
	if len(schema) > maxSchemaBytes {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrInvalidSchema, maxSchemaBytes)
	}
	parsed, err := parseSchema(schema)
	if err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, schema); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return &Model{
		ID:          ref.ID,
		Title:       shorten(parsed.Title),
		Description: shorten(parsed.Description),
		Schema:      compact.Bytes(),
	}, nil
}

// SameSchema reports whether two documents say the same, whatever the order of their keys.
func SameSchema(a, b json.RawMessage) bool {
	left, errLeft := canonical(a)
	right, errRight := canonical(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}

func canonical(doc json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func parseSchema(doc json.RawMessage) (*jsonschema.Schema, error) {
	if trimmed := bytes.TrimSpace(doc); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: want a JSON object", ErrInvalidSchema)
	}
	schema := &jsonschema.Schema{}
	if err := json.Unmarshal(doc, schema); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	keepOrder(schema, doc)
	return schema, nil
}

func shorten(s string) string {
	if r := []rune(s); len(r) > maxTextLength {
		return string(r[:maxTextLength])
	}
	return s
}

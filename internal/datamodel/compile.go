package datamodel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// refBase is the address of the models inside a schema, as in {"$ref": "fuse://data-models/address@2"}.
const (
	refScheme = "fuse"
	refHost   = "data-models"
	refBase   = refScheme + "://" + refHost + "/"
)

// Store finds saved models. Version 0 is the latest one. It returns ErrNotFound when there is none.
type Store interface {
	Find(id string, version int) (*Model, error)
}

// Registry loads models ready to use.
type Registry struct {
	store Store
}

// NewRegistry returns a Registry over the saved models.
func NewRegistry(store Store) *Registry {
	return &Registry{store: store}
}

// Compiled is a model with its references to other models loaded.
type Compiled struct {
	Model *Model

	root     *jsonschema.Schema
	resolved *jsonschema.Resolved
	// documents holds the root and every other model it refers to, by address.
	documents map[string]*jsonschema.Schema
}

// Load finds a model by reference ("customer" or "customer@2") and compiles it.
func (r *Registry) Load(reference string) (*Compiled, error) {
	ref, err := ParseReference(reference)
	if err != nil {
		return nil, err
	}
	model, err := r.store.Find(ref.ID, ref.Version)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ref, err)
	}
	return r.Compile(model)
}

// Compile resolves the references of a model, which may not be saved yet. The engine never fetches
// a schema over the network: a reference is inside the document or names another data model.
func (r *Registry) Compile(model *Model) (*Compiled, error) {
	root, err := parseSchema(model.Schema)
	if err != nil {
		return nil, err
	}
	base := refBase + model.ID
	c := &Compiled{Model: model, root: root, documents: map[string]*jsonschema.Schema{base: root}}
	c.resolved, err = root.Resolve(&jsonschema.ResolveOptions{
		BaseURI:          base,
		ValidateDefaults: true,
		Loader: func(uri *url.URL) (*jsonschema.Schema, error) {
			loaded, err := r.document(uri)
			if err == nil {
				c.documents[uri.String()] = loaded
			}
			return loaded, err
		},
	})
	if err != nil {
		// Only the document is at fault here, unless the store itself failed.
		if errors.Is(err, errStore) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return c, nil
}

// errStore marks a failure to read a referenced model that is not about the reference.
var errStore = errors.New("read data model")

func (r *Registry) document(uri *url.URL) (*jsonschema.Schema, error) {
	if uri.Scheme != refScheme || uri.Host != refHost {
		return nil, fmt.Errorf("a $ref must be inside the document or name a data model, as in %saddress", refBase)
	}
	ref, err := ParseReference(strings.TrimPrefix(uri.Path, "/"))
	if err != nil {
		return nil, err
	}
	model, err := r.store.Find(ref.ID, ref.Version)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%s: %w", ref, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w %s: %w", errStore, ref, err)
	}
	return parseSchema(model.Schema)
}

// Validate checks plain JSON data against the model.
func (c *Compiled) Validate(v any) error {
	return c.resolved.Validate(v)
}

// Document returns the schema as plain JSON data.
func (c *Compiled) Document() (map[string]any, error) {
	var doc map[string]any
	if err := json.Unmarshal(c.Model.Schema, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return doc, nil
}

package repositories

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// DataModelRepository stores data models and their versions (ADR-0060). Lookups return
// datamodel.ErrNotFound when the model or version does not exist.
type DataModelRepository interface {
	// Find returns one version of a model, or the latest when version is 0.
	Find(id string, version int) (*datamodel.Model, error)
	// List returns the latest version of every model, by id and without the schema.
	List() ([]*datamodel.Model, error)
	// ListVersions returns the versions of a model, newest first and without the schema.
	ListVersions(id string) ([]*datamodel.Model, error)
	// Add saves the model as its next version and sets Version and CreatedAt on it.
	Add(model *datamodel.Model) error
	// Delete removes a model with all its versions.
	Delete(id string) error
}

// DataModelObjectKey is where the schema of a version is kept in the object store.
func DataModelObjectKey(id string, version int) string {
	return fmt.Sprintf("data-models/%s/v%d/schema.json", id, version)
}

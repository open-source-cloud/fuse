// Package repositories data repositories for the application
package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

var (
	// ErrGraphNotFound is returned when a graph is not found
	ErrGraphNotFound = errors.New("graph not found")
	// ErrGraphNotModified is returned when a graph is not modified
	ErrGraphNotModified = errors.New("graph not modified")
	// ErrSchemaVersionNotFound is returned when a specific schema version is not found
	ErrSchemaVersionNotFound = errors.New("schema version not found")
)

type (
	// GraphSchemaListItem is lightweight metadata for listing stored graph schemas.
	GraphSchemaListItem struct {
		SchemaID string
		Name     string
		// Disabled is set when the schema is turned off.
		Disabled *workflow.Disabled
	}
	// GraphRepository defines the interface o a GraphRepository repository
	//
	// A deleted schema is not found by FindByID and is not in List, but its versions stay, because
	// past executions need them (ADR-0093).
	GraphRepository interface {
		FindByID(id string) (*workflow.Graph, error)
		// Save stores the graph. It brings a deleted schema back, turned on.
		Save(graph *workflow.Graph) error
		// Disable turns a schema off. One that is off already keeps its time and reason.
		Disable(id string, disabled workflow.Disabled) error
		// Enable turns a schema on.
		Enable(id string) error
		// Delete marks a schema as deleted.
		Delete(id string, at time.Time) error
		// List returns all stored schemas ordered by schema ID (ascending).
		List() ([]GraphSchemaListItem, error)

		// FindByIDAndVersion retrieves the graph for a specific schema version.
		FindByIDAndVersion(id string, version int) (*workflow.Graph, error)
		// SaveVersion persists a new SchemaVersion. If sv.IsActive is true the active-version
		// pointer for this schema is updated to sv.Version.
		SaveVersion(sv *workflow.SchemaVersion) error
		// ListVersions returns all recorded versions for a schema ordered by version ascending.
		ListVersions(schemaID string) ([]workflow.SchemaVersion, error)
		// SetActiveVersion updates the active version pointer and rebuilds the cached graph.
		SetActiveVersion(schemaID string, version int) error
		// GetVersionHistory returns aggregate version metadata for a schema.
		GetVersionHistory(schemaID string) (*workflow.SchemaVersionHistory, error)
	}
)

// FindGraphForExecution returns the active graph for an execution that exists already. It also finds a
// schema that was deleted since.
func FindGraphForExecution(graphs GraphRepository, id string) (*workflow.Graph, error) {
	graph, err := graphs.FindByID(id)
	if !errors.Is(err, ErrGraphNotFound) {
		return graph, err
	}
	history, err := graphs.GetVersionHistory(id)
	if err != nil {
		return nil, err
	}
	return graphs.FindByIDAndVersion(id, history.ActiveVersion)
}

package repositories

import (
	"errors"

	workflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// ErrAwakeableNotFound is returned when an awakeable is not found
var ErrAwakeableNotFound = errors.New("awakeable not found")

// AwakeableRepository defines the interface for awakeable persistence
type AwakeableRepository interface {
	Save(awakeable *workflow.Awakeable) error
	FindByID(id string) (*workflow.Awakeable, error)
	// FindPending returns the pending awakeables of a workflow, oldest first.
	FindPending(workflowID string) ([]*workflow.Awakeable, error)
	// FindWaiting returns the awakeables with a key that can still be resolved, newest first: they are
	// pending, their deadline did not pass and their workflow did not end.
	FindWaiting(environment, key string) ([]*workflow.Awakeable, error)
	// FindResolvedBy returns the awakeables with a key that resolvedBy resolved, newest first, without
	// their results.
	FindResolvedBy(environment, key, resolvedBy string) ([]*workflow.Awakeable, error)
	// Resolve ends a pending awakeable with a result. It returns ErrAwakeableNotFound when the
	// awakeable does not exist or already ended. resolvedBy names who did it, for FindResolvedBy, and
	// may be empty.
	Resolve(id string, result map[string]any, resolvedBy string) error
	// Close ends a pending awakeable without a result, as timed out or cancelled. It returns
	// ErrAwakeableNotFound when the awakeable does not exist or already ended.
	Close(id string, status workflow.AwakeableStatus) error
}

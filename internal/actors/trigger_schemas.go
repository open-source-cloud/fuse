package actors

import (
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// triggerSchemas reads the schemas for a trigger that keeps something running for each of them. It
// is not safe for concurrent use.
type triggerSchemas struct {
	graphs services.GraphService
	failed map[string]bool // schemas whose last read failed
}

// newExecutionRefusal returns why a new execution of a schema cannot start: it is turned off, or does
// not exist (any more). It is nil when the schema cannot be read now.
func newExecutionRefusal(graphs services.GraphService, schemaID string) error {
	graph, err := graphs.FindByID(schemaID)
	switch {
	case errors.Is(err, repositories.ErrGraphNotFound):
		return fmt.Errorf("workflow %q does not exist", schemaID)
	case err == nil && graph.Disabled() != nil:
		return fmt.Errorf("workflow %q is turned off", schemaID)
	default:
		return nil
	}
}

// each calls use for every schema that is not turned off, and unread for one that is saved but could
// not be read now, so the caller can keep what it has for it. A failure is logged when it starts, not
// on every read.
func (t *triggerSchemas) each(logf func(string, ...any), use func(*internalworkflow.Graph), unread func(schemaID string)) error {
	items, err := t.graphs.ListSchemas()
	if err != nil {
		return err
	}
	failed := make(map[string]bool)
	for _, item := range items {
		graph, err := t.graphs.FindByID(item.SchemaID)
		if errors.Is(err, repositories.ErrGraphNotFound) {
			continue // deleted after the list was read
		}
		if err != nil {
			failed[item.SchemaID] = true
			if !t.failed[item.SchemaID] {
				logf("schema %s could not be read, its trigger stays as it was: %s", item.SchemaID, err)
			}
			unread(item.SchemaID)
			continue
		}
		if graph.Disabled() == nil {
			use(graph)
		}
	}
	t.failed = failed
	return nil
}

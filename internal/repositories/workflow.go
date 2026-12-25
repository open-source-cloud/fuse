package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

// ErrWorkflowNotFound is returned when a workflow does not exist.
var ErrWorkflowNotFound = errors.New("workflow not found")

// ErrSubWorkflowRefNotFound is returned for a workflow that no other workflow started.
var ErrSubWorkflowRefNotFound = errors.New("sub-workflow ref not found")

// ErrWorkflowExists is returned by Create when a workflow with the same id is already saved.
var ErrWorkflowExists = errors.New("workflow already exists")

// ExecutionListItem is a lightweight projection of a workflow for list endpoints.
type ExecutionListItem struct {
	WorkflowID string    `json:"workflowId"`
	SchemaID   string    `json:"schemaId"`
	State      string    `json:"state"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// ExecutionListFilter defines the query parameters for listing executions.
type ExecutionListFilter struct {
	SchemaID string    // optional: empty lists the executions of every schema
	Status   string    // optional filter by state
	From     time.Time // optional: created_at >= from
	To       time.Time // optional: created_at <= to
	Page     int
	Size     int
}

// ExecutionListResult is a paginated result for listing executions.
type ExecutionListResult struct {
	Items    []ExecutionListItem `json:"items"`
	Total    int                 `json:"total"`
	Page     int                 `json:"page"`
	Size     int                 `json:"size"`
	LastPage int                 `json:"lastPage"`
}

type (
	// WorkflowRepository defines the interface o a WorkflowRepository repository
	WorkflowRepository interface {
		Exists(id string) bool
		Get(id string) (*workflow.Workflow, error)
		Save(workflow *workflow.Workflow) error
		// Create saves a new workflow and returns ErrWorkflowExists, changing nothing, when one
		// with the same id is already saved. Two nodes that start the same id (for example a
		// queue message received by two replicas) therefore cannot overwrite each other. The
		// journal entries the workflow already has are saved with it, all or nothing.
		Create(workflow *workflow.Workflow) error
		// FindByState returns workflow IDs for workflows in any of the given states
		FindByState(states ...workflow.State) ([]string, error)
		// SaveSubWorkflowRef stores a parent-child workflow relationship
		SaveSubWorkflowRef(ref *workflow.SubWorkflowRef) error
		// FindSubWorkflowRef finds a sub-workflow reference by child workflow ID
		FindSubWorkflowRef(childID string) (*workflow.SubWorkflowRef, error)
		// FindActiveSubWorkflows finds all sub-workflow references for a parent
		FindActiveSubWorkflows(parentID string) ([]*workflow.SubWorkflowRef, error)
		// GetSnapshotRef returns the object store key of the execution snapshot (empty if not set)
		GetSnapshotRef(workflowID string) (string, error)
		// SetSnapshotRef records the object store key of the execution snapshot
		SetSnapshotRef(workflowID string, snapshotRef string) error
		// FindExecutions returns a paginated list of workflow executions filtered by schema, status, and time range.
		FindExecutions(filter ExecutionListFilter) (*ExecutionListResult, error)
	}
)

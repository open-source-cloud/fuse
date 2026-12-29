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
	WorkflowID string `json:"workflowId"`
	SchemaID   string `json:"schemaId"`
	State      string `json:"state"`
	// Environment is where the execution resolves its secrets.
	Environment string `json:"environment"`
	// Error is the start of why the execution failed. The trace has all of it.
	Error string `json:"error,omitempty"`
	// Metadata is what the schema's runMetadata keeps of the execution (ADR-0098).
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`
}

const (
	// MaxTraceError is the most characters of an error that are stored with a trace.
	MaxTraceError = 2048
	// MaxListedError is the most characters of an error in a list of executions.
	MaxListedError = 300
)

// ExecutionListFilter defines the query parameters for listing executions.
type ExecutionListFilter struct {
	WorkflowID string    // optional: only this execution
	SchemaID   string    // optional: empty lists the executions of every schema
	ParentID   string    // optional: only executions that this one started
	Status     string    // optional filter by state
	From       time.Time // optional: created_at >= from
	To         time.Time // optional: created_at <= to
	// Environment is optional.
	Environment string
	// Error lists only failed executions whose error has this text, in upper or lower case. Optional.
	Error string
	// Metadata lists only executions that have all of these values, by name. Optional.
	Metadata map[string]string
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
		// CreateClaimed does the same and claims the workflow for nodeID in the same step (ADR-0018).
		CreateClaimed(workflow *workflow.Workflow, nodeID string) error
		// FindByState returns workflow IDs for workflows in any of the given states
		FindByState(states ...workflow.State) ([]string, error)
		// SaveSubWorkflowRef stores a parent-child workflow relationship
		SaveSubWorkflowRef(ref *workflow.SubWorkflowRef) error
		// FindSubWorkflowRef finds a sub-workflow reference by child workflow ID
		FindSubWorkflowRef(childID string) (*workflow.SubWorkflowRef, error)
		// FindActiveSubWorkflows finds all sub-workflow references for a parent
		FindActiveSubWorkflows(parentID string) ([]*workflow.SubWorkflowRef, error)
		// FindExecutions returns one page of the workflow executions that pass the filter, newest first.
		FindExecutions(filter ExecutionListFilter) (*ExecutionListResult, error)
		// FindRunMetadata returns what a workflow keeps for lists (ADR-0098), empty when it has nothing.
		FindRunMetadata(workflowID string) (map[string]string, error)
	}
)

package repositories

import (
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

// ErrReplayBatchNotFound is returned when a batch of replays does not exist.
var ErrReplayBatchNotFound = errors.New("replay batch not found")

// ReplayClaimTimeout is how long a node has to start a replay it claimed from a batch. After that
// another node starts it, under the same workflow ID.
const ReplayClaimTimeout = time.Minute

// ReplayBatchState is the state of a batch.
type ReplayBatchState string

// States of a batch.
const (
	ReplayBatchRunning   ReplayBatchState = "running"
	ReplayBatchFinished  ReplayBatchState = "finished"
	ReplayBatchCancelled ReplayBatchState = "cancelled"
)

// ReplayItemState is the state of one execution of a batch.
type ReplayItemState string

// States of an execution of a batch.
const (
	ReplayItemPending   ReplayItemState = "pending"
	ReplayItemClaimed   ReplayItemState = "claimed"
	ReplayItemStarted   ReplayItemState = "started"
	ReplayItemSkipped   ReplayItemState = "skipped"
	ReplayItemCancelled ReplayItemState = "cancelled"
)

type (
	// ReplayBatch is one request to replay many executions of a schema.
	ReplayBatch struct {
		ID       string
		SchemaID string
		// SchemaVersion is the version to run on. 0 is the version each execution had.
		SchemaVersion int
		Options       workflow.ReplayOptions
		State         ReplayBatchState
		CreatedAt     time.Time
		EndedAt       *time.Time
	}

	// ReplayItem is one execution of a batch.
	ReplayItem struct {
		Position         int
		SourceWorkflowID string
		State            ReplayItemState
		// WorkflowID is the replay. Empty until a node takes the item.
		WorkflowID string
		// WorkflowState is the state of the replay. Empty when it does not exist (any more).
		WorkflowState string
		// Reason says why the execution was skipped.
		Reason string
	}

	// ReplayBatchCount is how many items of a batch are in a state. WorkflowState is as in ReplayItem.
	ReplayBatchCount struct {
		State         ReplayItemState
		WorkflowState string
		Items         int
	}

	// ReplaySourceFilter selects ended executions to replay. Sub-workflows and executions that are
	// replays themselves are left out: they run again with their parent and their source.
	ReplaySourceFilter struct {
		SchemaID string
		// Status is a terminal state. Empty means any of them.
		Status string
		// From and To bound the time the execution was created. Zero means no bound.
		From time.Time
		To   time.Time
	}

	// ReplayRepository stores executions that replay another one, and batches of them (ADR-0080).
	ReplayRepository interface {
		// Create saves a new execution on its own version of the schema, with the journal it starts
		// from, all or nothing. It returns ErrWorkflowExists when the workflow ID is taken.
		Create(wf *workflow.Workflow, sourceID string, schemaVersion int, entries []workflow.JournalEntry) error
		// FindSource returns the execution that a workflow replays, or "" when it is not a replay.
		FindSource(workflowID string) (string, error)
		// SchemaVersion returns the version an execution started with, or 0 when it is not known.
		SchemaVersion(workflowID string) (int, error)

		// FindSources returns the IDs of up to limit executions to replay, oldest first.
		FindSources(filter ReplaySourceFilter, limit int) ([]string, error)
		// CreateBatch saves a batch with its executions, in order.
		CreateBatch(batch ReplayBatch, sourceIDs []string) error
		// FindBatch returns a batch and how many of its items are in each state.
		FindBatch(batchID string) (*ReplayBatch, []ReplayBatchCount, error)
		// FindBatchItems returns up to limit items with a position above after.
		FindBatchItems(batchID string, after, limit int) ([]ReplayItem, error)
		// FindRunningBatches returns the batches that still have replays to start or to wait for.
		FindRunningBatches() ([]ReplayBatch, error)
		// ClaimItems takes items for this node to start, so that no more than maxRunning replays of
		// the batch run at a time on all nodes. It returns none when another node is claiming. A
		// batch whose replays all ended becomes finished.
		ClaimItems(batchID string, maxRunning int) ([]ReplayItem, error)
		// EndItem records what became of a claimed item: started, or skipped with a reason.
		EndItem(batchID string, position int, state ReplayItemState, reason string) error
		// CancelBatch stops a running batch from starting more replays. It returns false when the
		// batch had already ended.
		CancelBatch(batchID string) (bool, error)
	}
)

// ReplayBatchPrefix is where the payloads of a batch are in the object store.
func ReplayBatchPrefix(batchID string) string {
	return fmt.Sprintf("replays/%s/", batchID)
}

// maxReplayReason is the longest reason stored for a skipped execution.
const maxReplayReason = 500

// ReplayReason cuts a reason to what the database keeps.
func ReplayReason(reason string) string {
	if runes := []rune(reason); len(runes) > maxReplayReason {
		return string(runes[:maxReplayReason])
	}
	return reason
}

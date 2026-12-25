package repositories

import "time"

type (
	// DebounceRequest adds the workflow of an event to the window of its key (ADR-0094).
	DebounceRequest struct {
		WorkflowID string
		SchemaID   string
		// Key is the value of the debounce key, or "" for a schema without one.
		Key string
		// Wait is how long nothing else may arrive before the window closes.
		Wait time.Duration
		// MaxWait is the longest the window stays open after its first event.
		MaxWait time.Duration
	}

	// DebounceState says what a workflow does about its window.
	DebounceState int

	// DebouncedWorkflow is the workflow of a window that closed.
	DebouncedWorkflow struct {
		WorkflowID string
		SchemaID   string
	}

	// DebounceRepository joins the workflows of events that repeat. The latest of them waits until its
	// window closes and runs, and the others end without running. Windows belong to no replica.
	DebounceRepository interface {
		// Join adds the workflow to the open window of its key, or opens one. The latest workflow,
		// by the order in which they were saved, takes the place of the one that waited. That one is
		// claimed for nodeID, which must end it, and returned as replaced. Asking again changes
		// nothing. The workflow must be saved.
		Join(nodeID string, req DebounceRequest) (state DebounceState, replaced string, err error)
		// Leave closes the window in which the workflow waits and claims the workflow for nodeID,
		// which must end it. It returns false when the workflow does not wait.
		Leave(nodeID, workflowID string) (bool, error)
		// Close closes the windows whose time has come, up to MaxClosedWindows of them, claims
		// their workflows for nodeID and returns them.
		Close(nodeID string) ([]DebouncedWorkflow, error)
		// AnyOpen reports whether some window is open.
		AnyOpen() (bool, error)
		// JoinedInto returns the workflow that runs in the place of this one, or "" when there is none.
		JoinedInto(workflowID string) (string, error)
	}
)

const (
	// DebounceWaits is a workflow that waits until its window closes.
	DebounceWaits DebounceState = iota
	// DebounceReady is a workflow whose window closed, so it may run.
	DebounceReady
	// DebounceJoined is a workflow whose event was joined into a later one, so it must not run.
	DebounceJoined
)

// MaxClosedWindows bounds what one Close call does.
const MaxClosedWindows = 100

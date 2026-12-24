package runwait

import (
	"context"
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// Run is what is known about an execution when the wait for it is over.
type Run struct {
	WorkflowID string
	SchemaID   string
	State      workflow.State
	// Response is set when a system/respond node answered. The execution may still go on.
	Response *workflow.Response
	// Result is the result of an execution that finished.
	Result any
	// Error says why the execution failed. It may have internal details.
	Error string
}

// Answered reports whether there is something to give to the caller.
func (r *Run) Answered() bool { return r.Response != nil || r.State.IsTerminal() }

// Waiter waits for executions.
type Waiter struct {
	hub       *Hub
	workflows repositories.WorkflowRepository
	journals  repositories.JournalRepository
	maxWait   time.Duration
}

// NewWaiter returns a Waiter that never makes a caller wait longer than maxWait.
func NewWaiter(hub *Hub, workflows repositories.WorkflowRepository, journals repositories.JournalRepository, maxWait time.Duration) *Waiter {
	return &Waiter{hub: hub, workflows: workflows, journals: journals, maxWait: maxWait}
}

// MaxWait is the longest wait.
func (w *Waiter) MaxWait() time.Duration { return w.maxWait }

// Wait returns the execution as soon as it ends or a system/respond node answers, and otherwise as it
// is when the wait is over. It does not wait for one that is parked: waiting for an event, a person,
// or a sleep longer than the wait. An unknown execution is repositories.ErrWorkflowNotFound, but only
// after the wait, because an execution is stored a moment after it is triggered.
func (w *Waiter) Wait(ctx context.Context, workflowID string, wait time.Duration) (*Run, error) {
	wait = max(min(wait, w.maxWait), 0)
	deadline := time.Now().Add(wait)
	return Poll(ctx, w.hub, workflowID, wait, func() (*Run, bool, error) {
		wf, err := w.workflows.Get(workflowID)
		if errors.Is(err, repositories.ErrWorkflowNotFound) || (err == nil && wf == nil) {
			return nil, false, repositories.ErrWorkflowNotFound
		}
		if err != nil {
			return nil, true, err
		}
		return w.read(wf, deadline)
	})
}

func (w *Waiter) read(wf *workflow.Workflow, deadline time.Time) (*Run, bool, error) {
	// The state goes first: once it is final the outputs are complete.
	schema := wf.Schema()
	run := &Run{WorkflowID: wf.ID().String(), SchemaID: schema.ID, State: wf.State()}
	outputs := wf.AggregatedOutputSnapshot()
	run.Response = schema.Response(outputs)
	switch run.State {
	case workflow.StateFinished:
		run.Result = schema.Result(outputs)
	case workflow.StateError:
		entries, err := w.journals.LoadAll(run.WorkflowID)
		if err != nil {
			return nil, true, err
		}
		if trace := workflow.BuildTrace(run.WorkflowID, run.SchemaID, entries); trace.Error != nil {
			run.Error = *trace.Error
		}
	case workflow.StateSleeping:
		if run.Response != nil {
			break
		}
		entries, err := w.journals.LoadAll(run.WorkflowID)
		if err != nil {
			return nil, true, err
		}
		return run, workflow.IsParked(schema, entries, deadline), nil
	}
	return run, run.Answered(), nil
}

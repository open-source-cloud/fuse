package services

import (
	"sync"
	"time"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// acceptedKept is how long an accepted workflow waits here for its start. One that is not taken, because
// its trigger message was lost, starts from the database (ADR-0018).
const acceptedKept = time.Minute

// AcceptedWorkflows holds the workflows that this node saved and claimed and is about to start, so the
// start does not read them back from the database.
type AcceptedWorkflows struct {
	mu        sync.Mutex
	workflows map[workflow.ID]acceptedWorkflow
	cleaned   time.Time
}

type acceptedWorkflow struct {
	workflow *internalworkflow.Workflow
	at       time.Time
}

// NewAcceptedWorkflows creates an empty AcceptedWorkflows.
func NewAcceptedWorkflows() *AcceptedWorkflows {
	return &AcceptedWorkflows{workflows: map[workflow.ID]acceptedWorkflow{}, cleaned: time.Now()}
}

// Keep holds a workflow that was claimed at the given time.
func (a *AcceptedWorkflows) Keep(wf *internalworkflow.Workflow, claimed time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.cleaned) > acceptedKept {
		a.cleaned = time.Now()
		for id, kept := range a.workflows {
			if time.Since(kept.at) > acceptedKept {
				delete(a.workflows, id)
			}
		}
	}
	a.workflows[wf.ID()] = acceptedWorkflow{workflow: wf, at: claimed}
}

// Take returns a workflow once, or nil when it is not here or was claimed longer ago than maxAge.
func (a *AcceptedWorkflows) Take(id workflow.ID, maxAge time.Duration) *internalworkflow.Workflow {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept, ok := a.workflows[id]
	if !ok {
		return nil
	}
	delete(a.workflows, id)
	if time.Since(kept.at) > maxAge {
		return nil
	}
	return kept.workflow
}

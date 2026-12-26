// Package workertask holds the steps that a worker takes from the engine (ADR-0097).
package workertask

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrNotFound is returned for a task that does not exist, or no longer does.
	ErrNotFound = errors.New("worker task not found")
	// ErrLeaseLost is returned to a worker that no longer has the task: its lease ended and the task
	// went to another worker, the step failed, or the workflow ended.
	ErrLeaseLost = errors.New("the task is no longer yours")
)

// Task is one try of a step, for a worker to take.
type Task struct {
	ID         int64
	WorkflowID workflow.ID
	ExecID     workflow.ExecID
	PackageID  string
	// FunctionID is the ID inside the package, without the package ID.
	FunctionID  string
	Environment string
	// Retry counts how many times the step failed before this try.
	Retry int
	// AcceptsFiles says that the worker may return files. The tools of an agent may not.
	AcceptsFiles bool
	// InputRef is the key of the Payload in the object store.
	InputRef string

	// StepKey is as in workflow.ExecutionInfo. It is stored with the input.
	StepKey string

	// Deliveries counts how many times the task was handed out.
	Deliveries int
	// Lease identifies the worker that has the task. It is empty when nobody has it.
	Lease  string
	Worker string
	// FreeAt is when a worker may take the task: the end of the lease when somebody has it.
	FreeAt time.Time
}

// TakeRequest asks for tasks of one package.
type TakeRequest struct {
	PackageID string
	// FunctionIDs limits the functions. Empty means all.
	FunctionIDs   []string
	Max           int
	Lease         time.Duration
	Worker        string
	MaxDeliveries int
}

// Overdue selects the tasks that no worker is going to finish: free for longer than WaitedFor, or
// free after MaxDeliveries deliveries.
type Overdue struct {
	WaitedFor     time.Duration
	MaxDeliveries int
	Limit         int
}

// Sender delivers messages to actors.
type Sender interface {
	Send(to any, message any) error
}

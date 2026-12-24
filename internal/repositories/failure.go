package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/failure"
)

// ErrFailureNotFound is returned when a workflow has no recorded failure.
var ErrFailureNotFound = errors.New("workflow failure not found")

// FailureRepository stores failed workflows and the notices about them (ADR-0057).
type FailureRepository interface {
	// Create stores a failure with its notices. It returns false, changing nothing, when the
	// workflow already has one.
	Create(f *failure.Failure) (bool, error)
	// FindByWorkflow returns the failure of a workflow, with its notices in order.
	FindByWorkflow(workflowID string) (*failure.Failure, error)
	// FindPending returns the notices that still have to be sent, the most urgent first.
	FindPending(limit int) ([]failure.PendingNotice, error)
	// Claim takes a due notice until the given time and counts an attempt. Only one caller gets
	// true for the same attempt.
	Claim(workflowID string, position int, now, until time.Time) (bool, error)
	// Update stores the status, next attempt, sent time and error of a notice.
	Update(workflowID string, n failure.Notice) error
}

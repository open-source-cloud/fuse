package repositories

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/runend"
)

// RunEndRepository stores how runs ended and the notices about it (ADR-0099).
type RunEndRepository interface {
	// Create stores an ending with its notices. It returns false, changing nothing, when that ending
	// is already stored.
	Create(end *runend.End) (bool, error)
	// FindByWorkflow returns the endings of a run with their notices, the oldest first. It is empty
	// when nobody had to be told.
	FindByWorkflow(workflowID string) ([]*runend.End, error)
	// FindPending returns the notices that still have to be sent, the most urgent first.
	FindPending(limit int) ([]runend.PendingNotice, error)
	// Claim takes a due notice until the given time and counts an attempt. Only one caller gets true
	// for the same attempt.
	Claim(key runend.Key, now, until time.Time) (bool, error)
	// Update stores the status, next attempt, sent time and error of a notice.
	Update(key runend.Key, n runend.Notice) error
}

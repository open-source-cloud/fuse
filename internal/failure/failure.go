// Package failure holds the record of a failed workflow and the notices sent about it (ADR-0057).
package failure

import (
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Status is the state of a notice.
type Status string

const (
	// StatusPending means the notice still has to be sent, or is being sent.
	StatusPending Status = "pending"
	// StatusSent means the channel accepted the notice.
	StatusSent Status = "sent"
	// StatusFailed means every attempt failed.
	StatusFailed Status = "failed"
)

type (
	// Failure is the first time a workflow ended in error. Notices has one entry per destination.
	Failure struct {
		WorkflowID workflow.ID
		// NodeID is the node that failed. Empty when no single node did, as with a workflow timeout.
		NodeID   string
		Error    string
		FailedAt time.Time
		Notices  []Notice
	}

	// Notice is one message about a failure, to one destination.
	Notice struct {
		// Position is the place of the destination in the notify list it came from.
		Position int
		Channel  string
		Status   Status
		Attempts int
		// NextAttemptAt is when a pending notice may be sent. While it is being sent this is when
		// another node may take it over.
		NextAttemptAt time.Time
		SentAt        *time.Time
		// Error is why the last attempt failed.
		Error string
	}

	// PendingNotice points at a notice that still has to be sent.
	PendingNotice struct {
		WorkflowID    workflow.ID
		Position      int
		NextAttemptAt time.Time
	}
)

// NoticeAt returns the notice at position, or nil.
func (f *Failure) NoticeAt(position int) *Notice {
	for i := range f.Notices {
		if f.Notices[i].Position == position {
			return &f.Notices[i]
		}
	}
	return nil
}

// Clone returns a deep copy.
func (f *Failure) Clone() *Failure {
	c := *f
	c.Notices = make([]Notice, len(f.Notices))
	for i, n := range f.Notices {
		if n.SentAt != nil {
			at := *n.SentAt
			n.SentAt = &at
		}
		c.Notices[i] = n
	}
	return &c
}

// Package runend holds the record of how a run ended and the notices sent about it (ADR-0099).
package runend

import (
	"fmt"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Status is the state of a notice.
type Status string

const (
	// StatusPending means the notice still has to be sent, or is being sent.
	StatusPending Status = "pending"
	// StatusSent means the receiver accepted the notice.
	StatusSent Status = "sent"
	// StatusFailed means every attempt failed.
	StatusFailed Status = "failed"
)

// Source says which list a destination comes from.
type Source string

const (
	// SourceWorkflow is the onEnd of the workflow schema.
	SourceWorkflow Source = "workflow"
	// SourceEngine is the list of the engine, RUN_END_NOTIFY.
	SourceEngine Source = "engine"
)

type (
	// End is one ending of a run. A failed run that is retried by hand ends again.
	End struct {
		WorkflowID workflow.ID
		// Sequence is the place of the end in the journal of the run. A crash repeats it, and another
		// ending has a higher one.
		Sequence uint64
		State    string
		// NodeID is the node that failed. Empty when no single node did.
		NodeID  string
		Error   string
		EndedAt time.Time
		Notices []Notice
	}

	// Notice is the message about an ending, to one destination.
	Notice struct {
		Source   Source
		Position int
		Status   Status
		Attempts int
		// NextAttemptAt is when a pending notice may be sent. While it is being sent this is when
		// another node may take it over.
		NextAttemptAt time.Time
		SentAt        *time.Time
		// Error is why the last attempt failed.
		Error string
	}

	// Key points at one notice.
	Key struct {
		WorkflowID workflow.ID
		Sequence   uint64
		Source     Source
		Position   int
	}

	// PendingNotice is a notice that still has to be sent.
	PendingNotice struct {
		Key
		NextAttemptAt time.Time
	}
)

// MessageID is the same in every attempt, so a receiver can tell a repeated notice.
func (e *End) MessageID() string { return fmt.Sprintf("%s-%d", e.WorkflowID, e.Sequence) }

// Key returns what points at a notice of this ending.
func (e *End) Key(n Notice) Key {
	return Key{WorkflowID: e.WorkflowID, Sequence: e.Sequence, Source: n.Source, Position: n.Position}
}

// NoticeAt returns the notice of a destination, or nil.
func (e *End) NoticeAt(source Source, position int) *Notice {
	for i := range e.Notices {
		if e.Notices[i].Source == source && e.Notices[i].Position == position {
			return &e.Notices[i]
		}
	}
	return nil
}

// Clone returns a deep copy.
func (e *End) Clone() *End {
	c := *e
	c.Notices = slices.Clone(e.Notices)
	for i, n := range c.Notices {
		if n.SentAt != nil {
			at := *n.SentAt
			c.Notices[i].SentAt = &at
		}
	}
	return &c
}

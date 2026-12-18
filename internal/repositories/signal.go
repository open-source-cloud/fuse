package repositories

import "github.com/open-source-cloud/fuse/internal/signals"

type (
	// SignalRepository stores signals for workflows until the replica that runs the workflow
	// delivers them (#103). A signal is claimed before it is sent and released if the send
	// fails, so at most one replica delivers it at a time.
	SignalRepository interface {
		// Enqueue stores a signal. It returns false when a signal with the same key exists.
		Enqueue(sig *signals.Signal) (bool, error)
		// Claim marks one signal as being delivered. It returns false if another replica
		// claimed or delivered it first.
		Claim(id int64) (bool, error)
		// ClaimPending claims up to limit undelivered signals. With ownerNodeID set, only
		// signals for workflows claimed by that node are returned.
		ClaimPending(ownerNodeID string, limit int) ([]*signals.Signal, error)
		// Release returns a claimed signal to the queue after a failed send.
		Release(id int64) error
		// DropForEndedWorkflows marks undelivered signals of finished, failed or cancelled
		// workflows as delivered, since nothing can consume them. Returns how many it dropped.
		DropForEndedWorkflows() (int, error)
	}
)

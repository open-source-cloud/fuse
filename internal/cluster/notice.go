package cluster

import (
	"errors"

	"ergo.services/ergo/gen"
	"ergo.services/ergo/net/edf"
)

// Kinds of notice.
const (
	// NoticeSignalStored says that a signal waits in the database for the node that runs its workflow.
	NoticeSignalStored = "signal_stored"
	// NoticePackageSaved says that a package changed.
	NoticePackageSaved = "package_saved"
	// NoticeWorkerTask, followed by a package ID, says that a step of the package waits for a worker.
	NoticeWorkerTask = "worker_task:"
)

// Notice tells the other nodes to look at the database now instead of at their next poll. It
// carries no data, so losing one only costs time.
type Notice struct {
	Kind string
	From string
}

// Publish asks the peer notices actor of this node to tell the others.
type Publish struct {
	Kind string
}

// RegisterTypes lets notices cross the ergo network. Call it before the node starts.
func RegisterTypes() error {
	if err := edf.RegisterTypeOf(Notice{}); err != nil && !errors.Is(err, gen.ErrTaken) {
		return err
	}
	return nil
}

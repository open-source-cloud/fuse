package services

import (
	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
)

// ForwardSignal delivers a signal that is already stored to the workflow it is for (#103). When the
// workflow does not run on this replica the signal stays stored, the others are told, and it returns
// false. Without a store (memory driver) the workflow can only be here.
func ForwardSignal(sender workertask.Sender, store repositories.SignalRepository, sig *signals.Signal) (bool, error) {
	msg, err := sig.Message()
	if err != nil {
		return false, err
	}
	handlerName := gen.Atom(actornames.WorkflowHandlerName(sig.WorkflowID))
	if store == nil {
		return true, sender.Send(handlerName, msg)
	}
	claimed, err := store.Claim(sig.ID)
	if err != nil || !claimed {
		// The dispatcher took it, or it stays queued for the dispatcher.
		return false, nil //nolint:nilerr // the signal is stored; delivery continues asynchronously
	}
	if sendErr := sender.Send(handlerName, msg); sendErr != nil {
		if releaseErr := store.Release(sig.ID); releaseErr != nil {
			return false, releaseErr
		}
		_ = sender.Send(gen.Atom(actornames.PeerNoticesName), cluster.Publish{Kind: cluster.NoticeSignalStored})
		return false, nil
	}
	return true, nil
}

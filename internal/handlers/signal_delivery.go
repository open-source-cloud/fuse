package handlers

import (
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
)

// signalSender is the part of an actor that delivers messages.
type signalSender interface {
	Send(to any, message any) error
}

// signalOutcome says what happened to a signal.
type signalOutcome int

const (
	// signalDelivered means the workflow runs on this replica and got the message.
	signalDelivered signalOutcome = iota
	// signalQueued means the signal is stored and the replica running the workflow will pick it up.
	signalQueued
	// signalDuplicate means a signal with the same key was already accepted.
	signalDuplicate
)

// tellPeers asks for a notice to the other nodes. Without a cluster there is no actor to take it.
func tellPeers(sender signalSender, kind string) {
	_ = sender.Send(gen.Atom(actornames.PeerNoticesName), cluster.Publish{Kind: kind})
}

// deliverSignal hands a signal to the workflow it is for (#103). Without a signal store
// (single replica, memory driver) it sends to the local workflow actor only. With a store,
// the signal is persisted first; if the workflow runs on this replica it is delivered right
// away, otherwise the signal dispatcher of the replica that runs it delivers it.
func deliverSignal(sender signalSender, store repositories.SignalRepository, sig *signals.Signal) (signalOutcome, error) {
	msg, err := sig.Message()
	if err != nil {
		return 0, err
	}
	handlerName := gen.Atom(actornames.WorkflowHandlerName(sig.WorkflowID))

	if store == nil {
		if sendErr := sender.Send(handlerName, msg); sendErr != nil {
			return 0, sendErr
		}
		return signalDelivered, nil
	}

	inserted, err := store.Enqueue(sig)
	if err != nil {
		return 0, err
	}
	if !inserted {
		return signalDuplicate, nil
	}
	claimed, err := store.Claim(sig.ID)
	if err != nil || !claimed {
		// The dispatcher took it, or it stays queued for the dispatcher.
		return signalQueued, nil //nolint:nilerr // the signal is stored; delivery continues asynchronously
	}
	if sendErr := sender.Send(handlerName, msg); sendErr != nil {
		if releaseErr := store.Release(sig.ID); releaseErr != nil {
			return 0, releaseErr
		}
		tellPeers(sender, cluster.NoticeSignalStored)
		return signalQueued, nil
	}
	return signalDelivered, nil
}

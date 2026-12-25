package actors

import (
	"ergo.services/ergo/gen"
	"ergo.services/ergo/lib"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
)

// logSender is what an actor needs to leave a message for another replica.
type logSender interface {
	Log() gen.Log
	Send(to, message any) error
}

// cancelElsewhere leaves a cancel for the replica that runs the workflow. store is nil with the
// memory driver, where there is no other replica.
func cancelElsewhere(a logSender, workflows repositories.WorkflowRepository, store repositories.SignalRepository, msg messaging.CancelWorkflowMessage) {
	if store == nil {
		a.Log().Warning("cancel requested for unknown/finished workflow %s", msg.WorkflowID)
		return
	}
	wf, err := workflows.Get(msg.WorkflowID.String())
	if err != nil || wf == nil || wf.State().IsTerminal() {
		a.Log().Warning("cancel requested for unknown/finished workflow %s: %v", msg.WorkflowID, err)
		return
	}
	sig, err := signals.NewCancel(msg)
	if err == nil {
		_, err = store.Enqueue(sig)
		tellPeers(a, cluster.NoticeSignalStored)
	}
	if err != nil {
		a.Log().Error("failed to pass on the cancel of workflow %s: %s", msg.WorkflowID, err)
	}
}

// childResultElsewhere leaves the result of a child for the replica that runs its parent.
func childResultElsewhere(a logSender, store repositories.SignalRepository, msg messaging.SubWorkflowCompletedMessage) {
	if store == nil {
		a.Log().Error("failed to notify parent workflow %s: it does not run here", msg.ParentWorkflowID)
		return
	}
	sig, err := signals.NewSubWorkflowCompleted(msg)
	if err == nil {
		_, err = store.Enqueue(sig)
		tellPeers(a, cluster.NoticeSignalStored)
	}
	if err != nil {
		a.Log().Error("failed to store the result for parent workflow %s: %s", msg.ParentWorkflowID, err)
	}
}

// passOn handles what arrives while this instance stops because another replica runs the workflow, or
// because its journal could not be read. Another instance goes on with it, so nothing here may change it.
func (a *WorkflowHandler) passOn(msg messaging.Message) {
	switch args := msg.Args.(type) {
	case messaging.CancelWorkflowMessage:
		cancelElsewhere(a, a.workflowRepository, a.signalStore, args)
	case messaging.SubWorkflowCompletedMessage:
		childResultElsewhere(a, a.signalStore, args)
	default:
		a.Log().Warning("ignoring %s: this instance of the workflow is stopping", msg.Type)
	}
}

// passOnUnread gives the supervisor the cancels and retries that this instance did not read before it
// ended. Whoever sent them was told that they were accepted.
func (a *WorkflowHandler) passOnUnread(unread lib.QueueMPSC) {
	for {
		item, more := unread.Pop()
		if !more {
			return
		}
		envelope, ok := item.(*gen.MailboxMessage)
		if !ok {
			continue
		}
		msg, ok := envelope.Message.(messaging.Message)
		if !ok || (msg.Type != messaging.CancelWorkflow && msg.Type != messaging.RetryNode) {
			continue
		}
		if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
			a.Log().Error("failed to pass on %s, which came while the workflow was stopping: %s", msg.Type, err)
		}
	}
}

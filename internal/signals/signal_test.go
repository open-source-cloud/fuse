package signals_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAsyncResultSignal_RebuildsTheMessage(t *testing.T) {
	execID := workflow.NewExecID(2)
	output := workflow.NewFunctionSuccessOutput(map[string]any{"total": float64(3)})

	sig, err := signals.NewAsyncResult("wf-1", execID, output)
	require.NoError(t, err)
	msg, err := sig.Message()
	require.NoError(t, err)

	assert.Equal(t, "async:wf-1:"+execID.String(), sig.Key)
	require.Equal(t, messaging.AsyncFunctionResult, msg.Type)
	args := msg.Args.(messaging.AsyncFunctionResultMessage)
	assert.Equal(t, workflow.ID("wf-1"), args.WorkflowID)
	assert.Equal(t, execID, args.ExecID)
	assert.Equal(t, output, args.Output)
}

func TestAwakeableSignal_RebuildsTheMessage(t *testing.T) {
	execID := workflow.NewExecID(1)

	sig, err := signals.NewAwakeableResolved("wf-1", "awk-1", execID, 1, map[string]any{"approved": true})
	require.NoError(t, err)
	msg, err := sig.Message()
	require.NoError(t, err)

	assert.Equal(t, "awakeable:awk-1", sig.Key)
	require.Equal(t, messaging.AwakeableResolvedMsg, msg.Type)
	args := msg.Args.(messaging.AwakeableResolvedMessage)
	assert.Equal(t, "awk-1", args.AwakeableID)
	assert.Equal(t, execID, args.ExecID)
	assert.Equal(t, uint16(1), args.ThreadID)
	assert.Equal(t, true, args.Data["approved"])
}

func TestSignalMessage_RejectsUnknownKind(t *testing.T) {
	_, err := (&signals.Signal{Kind: "other", Payload: []byte(`{}`)}).Message()
	assert.Error(t, err)
}

func TestCancelSignal_RebuildsTheMessage(t *testing.T) {
	first, err := signals.NewCancel(messaging.CancelWorkflowMessage{WorkflowID: "wf-1", Reason: "not needed", SkipUndo: true})
	require.NoError(t, err)
	second, err := signals.NewCancel(messaging.CancelWorkflowMessage{WorkflowID: "wf-1", Reason: "not needed", SkipUndo: true})
	require.NoError(t, err)
	msg, err := first.Message()
	require.NoError(t, err)

	assert.NotEqual(t, first.Key, second.Key, "a retried workflow can be cancelled again")
	args, err := msg.CancelWorkflowMessage()
	require.NoError(t, err)
	assert.Equal(t, messaging.CancelWorkflowMessage{WorkflowID: "wf-1", Reason: "not needed", SkipUndo: true}, args)
}

func TestSubWorkflowCompletedSignal_RebuildsTheMessage(t *testing.T) {
	original := messaging.NewSubWorkflowCompletedMessage("parent", 2, workflow.NewExecID(2), "child", "finished",
		map[string]any{"total": float64(3)})

	sig, err := signals.NewSubWorkflowCompleted(original.Args.(messaging.SubWorkflowCompletedMessage))
	require.NoError(t, err)
	msg, err := sig.Message()
	require.NoError(t, err)

	assert.Equal(t, workflow.ID("parent"), sig.WorkflowID)
	assert.Equal(t, original, msg)
}

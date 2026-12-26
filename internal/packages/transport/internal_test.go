package transport

import (
	"context"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeHandle is a minimal actor.Handle for the async Execute path tests. Node()
// returns nil because these tests never reach the rebound Finish.
type fakeHandle struct{}

func (fakeHandle) Send(any, any) error { return nil }
func (fakeHandle) Node() gen.Node      { return nil }

// sendingNode is a node that keeps what is sent from it. Its other methods are not used here.
type sendingNode struct {
	gen.Node
	to, message any
}

func (n *sendingNode) Send(to, message any) error {
	n.to, n.message = to, message
	return nil
}

func TestSendAsyncFunctionResult_UsesHandlerAtom(t *testing.T) {
	t.Parallel()

	n := &sendingNode{}

	wfID := workflow.ID("550e8400-e29b-41d4-a716-446655440000")
	execID := workflow.NewExecID(1)
	out := workflow.FunctionOutput{Data: map[string]any{"k": "v"}}

	err := sendAsyncFunctionResult(n, wfID, execID, out)
	require.NoError(t, err)

	require.Equal(t, actornames.WorkflowHandlerName(wfID), n.to)

	msg, ok := n.message.(messaging.Message)
	require.True(t, ok, "expected messaging.Message, got %T", n.message)
	require.Equal(t, messaging.AsyncFunctionResult, msg.Type)
}

func TestSendAsyncFunctionResult_NilNode(t *testing.T) {
	t.Parallel()

	err := sendAsyncFunctionResult(nil, "wf", workflow.NewExecID(0), workflow.FunctionOutput{})
	require.ErrorIs(t, err, errNilNode)
}

func TestExecuteSync_RunsFunctionWithoutHandle(t *testing.T) {
	t.Parallel()

	called := false
	fn := func(_ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		called = true
		return workflow.NewFunctionResultSuccessWith(map[string]any{"ok": true}), nil
	}
	tr := NewInternalFunctionTransport(fn)

	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)
	res, err := tr.ExecuteSync(execInfo)
	require.NoError(t, err)
	require.True(t, called, "the function should run")
	assert.False(t, res.Async, "a synchronous invocation returns its result inline")
	assert.Equal(t, workflow.FunctionSuccess, res.Output.Status)
	assert.Equal(t, true, res.Output.Data["ok"])
}

func TestExecuteSync_NilExecutionInfoReturnsError(t *testing.T) {
	t.Parallel()

	tr := NewInternalFunctionTransport(func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		return workflow.NewFunctionResultSuccess(), nil
	})
	_, err := tr.ExecuteSync(nil)
	require.ErrorIs(t, err, errNilExecutionInfo)
}

func TestExecute_NilExecutionInfoReturnsError(t *testing.T) {
	t.Parallel()

	tr := NewInternalFunctionTransport(func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		return workflow.NewFunctionResultSuccess(), nil
	})
	_, err := tr.Execute(fakeHandle{}, nil)
	require.ErrorIs(t, err, errNilExecutionInfo)
}

// A nil function pointer reaches the transport when an internal package is decoded from
// persistence (PackagedFunction.Function is json:"-") and registered as executable. Executing
// it must return an error, never call a nil func value (which panics the worker and leaves the
// workflow stuck "running").
func TestExecute_NilFunctionReturnsError(t *testing.T) {
	t.Parallel()

	tr := NewInternalFunctionTransport(nil)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	_, err := tr.Execute(fakeHandle{}, execInfo)
	require.ErrorIs(t, err, errNilFunction)
}

func TestExecuteSync_NilFunctionReturnsError(t *testing.T) {
	t.Parallel()

	tr := NewInternalFunctionTransport(nil)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	_, err := tr.ExecuteSync(execInfo)
	require.ErrorIs(t, err, errNilFunction)
}

func TestExecuteAndWait(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	output := workflow.NewFunctionSuccessOutput(map[string]any{"ok": true})
	tests := map[string]struct {
		ctx  context.Context
		fn   workflow.Function
		want string // the error
	}{
		"answers at once": {ctx: context.Background(), fn: func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.FunctionResult{Output: output}, nil
		}},
		"answers later, and twice": {ctx: context.Background(), fn: func(info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			go func() {
				info.Finish(output)
				info.Finish(workflow.FunctionOutput{})
			}()
			return workflow.NewFunctionResultAsync(), nil
		}},
		"never answers": {ctx: ended, fn: func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultAsync(), nil
		}, want: "context canceled"},
		"panics": {ctx: context.Background(), fn: func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			panic("boom")
		}, want: "boom"},
		"no function": {ctx: context.Background(), want: errNilFunction.Error()},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := &InternalFunctionTransport{fn: tt.fn}

			got, err := tr.ExecuteAndWait(tt.ctx, workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil))

			if tt.want != "" {
				require.ErrorContains(t, err, tt.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, output, got)
		})
	}
}

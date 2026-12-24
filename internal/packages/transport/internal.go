package transport

import (
	"context"
	"fmt"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actor"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// sendAsyncFunctionResult delivers async completion to the workflow handler.
//
// Ergo gen.Node.Send only accepts gen.Atom, gen.PID, gen.ProcessID, or gen.Alias; other types
// return gen.ErrUnsupported ("not supported"). From WorkflowFunc pool workers, sending with a
// captured workflow-handler gen.PID has been observed to fail that way; addressing the handler by
// its registered gen.Atom name on the local node matches sync Send(string, ...) and succeeds.
func sendAsyncFunctionResult(n gen.Node, wfID workflow.ID, execID workflow.ExecID, output workflow.FunctionOutput) error {
	if n == nil {
		return errNilNode
	}
	handlerName := gen.Atom(actornames.WorkflowHandlerName(wfID))
	msg := messaging.NewAsyncFunctionResultMessage(wfID, execID, output)
	return n.Send(handlerName, msg)
}

// NewInternalFunctionTransport creates a new InternalFunctionTransport
func NewInternalFunctionTransport(fn workflow.Function) FunctionTransport {
	return &InternalFunctionTransport{
		fn: fn,
	}
}

// InternalFunctionTransport implements the Internal type of transport for calling Functions
type InternalFunctionTransport struct {
	fn workflow.Function
}

// Execute executes the function using internal transport
func (t *InternalFunctionTransport) Execute(handle actor.Handle, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	if t.fn == nil {
		return workflow.FunctionResult{}, errNilFunction
	}
	execInfo.Finish = func(result workflow.FunctionOutput) {
		if execInfo == nil {
			log.Error().Msg("async Finish invoked with nil ExecutionInfo")
			return
		}
		n := handle.Node()
		if err := sendAsyncFunctionResult(n, execInfo.WorkflowID, execInfo.ExecID, result); err != nil {
			log.Error().Err(err).
				Str("workflowID", string(execInfo.WorkflowID)).
				Str("execID", execInfo.ExecID.String()).
				Msg("failed to send async function result")
		}
	}
	return t.fn(execInfo)
}

// ExecuteSync runs the function synchronously with no worker handle. It is used
// for in-process tool invocation (ai/agent), where only synchronous functions are
// eligible, so the result is returned inline via FunctionResult and the worker
// pool / actor system is never involved. Finish is bound to a guard that logs and
// ignores any (unexpected) async-completion attempt rather than panicking.
func (t *InternalFunctionTransport) ExecuteSync(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	if t.fn == nil {
		return workflow.FunctionResult{}, errNilFunction
	}
	execInfo.Finish = func(workflow.FunctionOutput) {
		log.Error().Msg("synchronous tool invocation attempted async Finish; ignored (only sync functions are exposed as tools)")
	}
	return t.fn(execInfo)
}

// ExecuteAndWait runs the function outside the actor system and waits for its output, also when it
// completes through Finish. A panic of the function becomes an error.
func (t *InternalFunctionTransport) ExecuteAndWait(ctx context.Context, execInfo *workflow.ExecutionInfo) (output workflow.FunctionOutput, err error) {
	if execInfo == nil {
		return output, errNilExecutionInfo
	}
	if t.fn == nil {
		return output, errNilFunction
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("function panicked: %v", r)
		}
	}()
	finished := make(chan workflow.FunctionOutput, 1)
	execInfo.Finish = func(result workflow.FunctionOutput) {
		select {
		case finished <- result:
		default: // only the first result counts
		}
	}
	result, err := t.fn(execInfo)
	if err != nil {
		return output, err
	}
	if !result.Async {
		return result.Output, nil
	}
	select {
	case output = <-finished:
		return output, nil
	case <-ctx.Done():
		return output, ctx.Err()
	}
}

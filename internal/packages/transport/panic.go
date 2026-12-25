package transport

import (
	"fmt"
	"runtime/debug"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Go runs the work of a function that returned an async result, in its own goroutine. A panic there
// would stop the whole engine, so it fails the node instead.
func Go(execInfo *workflow.ExecutionInfo, work func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				execInfo.Finish(errorOutput(PanicError(execInfo, r)))
			}
		}()
		work()
	}()
}

// PanicError logs where a function panicked and returns the error its node fails with.
func PanicError(execInfo *workflow.ExecutionInfo, recovered any) error {
	event := log.Error().Str("stack", string(debug.Stack()))
	if execInfo != nil {
		event = event.Str("workflowID", execInfo.WorkflowID.String()).Str("execID", execInfo.ExecID.String())
	}
	event.Msg("a function panicked")
	return fmt.Errorf("the function panicked: %v", recovered)
}

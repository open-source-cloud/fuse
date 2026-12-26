package actors

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type registryWithout struct {
	packages.Registry
	err error
}

func (r registryWithout) Get(string) (*packages.LoadedPackage, error) {
	return nil, fmt.Errorf("%w: %w", packages.ErrLoadedPackageNotFound, r.err)
}

func TestWorkflowFunc_HandleMessage_DeletedPackageFailsTheStep(t *testing.T) {
	workflowID, execID := workflow.NewID(), workflow.NewExecID(1)
	for name, tt := range map[string]struct {
		err  error
		sent int
	}{
		"deleted":                 {repositories.ErrPackageNotFound, 1},
		"storage does not answer": {assert.AnError, 0},
	} {
		t.Run(name, func(t *testing.T) {
			process := &tracectxProcess{log: &tracectxLog{}}
			worker := &WorkflowFunc{packageRegistry: registryWithout{err: tt.err}}
			worker.Process = process

			require.NoError(t, worker.HandleMessage(gen.PID{}, traceCtxExecuteMessage(workflowID, execID)))

			require.Len(t, process.sent, tt.sent)
			if tt.sent == 0 {
				return
			}
			assert.Equal(t, actornames.WorkflowHandlerName(workflowID), process.sent[0].to)
			result, err := process.sent[0].message.(messaging.Message).FunctionResultMessage()
			require.NoError(t, err)
			assert.Equal(t, execID, result.ExecID)
			assert.Equal(t, workflow.FunctionError, result.Result.Output.Status)
			assert.Contains(t, result.Result.Output.Data["error"], traceCtxPackageID)
		})
	}
}

package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A retry of the step a replay starts from keeps the changed input, and reads its secrets again
// also after a restart.
func TestReplay_RetryOfTheStartKeepsChangedInputAndSecrets(t *testing.T) {
	store := secretStore(t, map[string]string{"api": "KEY-1"})
	source := secretWorkflow(t, oneStepSchema(
		InputMapping{Source: SourceSecret, Variable: "api", MapTo: "key"},
		InputMapping{Source: SourceSchema, Value: "old", MapTo: "limit"},
	), store)
	start := source.Trigger().(*workflowactions.RunFunctionAction)
	done := pkgworkflow.NewFunctionResultSuccessWith(map[string]any{})
	source.SetResultFor(start.FunctionExecID, &done)
	failStep(source, source.Next(start.ThreadID).(*workflowactions.RunFunctionAction))

	plan, err := PlanReplay(source.Graph(), source.Journal().Entries(), ReplayOptions{FromNode: "call", Input: map[string]any{"limit": "new"}})
	require.NoError(t, err)
	replay := newReplay(source.Graph(), plan)
	replay.SetSecretResolver(secrets.NewResolver(store, secretEnv))
	reused := replay.Start().(*workflowactions.RunFunctionAction)
	next, ok := replay.CompleteReused(reused.FunctionExecID)
	require.True(t, ok)
	call := next.(*workflowactions.RunFunctionAction)
	failStep(replay, call)

	resumed := restarted(t, replay, store)
	resumed.Resume()
	retried := retryStep(t, resumed, call.FunctionExecID)

	assert.Equal(t, "new", retried.Args["limit"])
	key, isSecret := retried.Args["key"].(secrets.SecretValue)
	require.True(t, isSecret, "got %v", retried.Args["key"])
	assert.Equal(t, "KEY-1", key.Reveal())
}

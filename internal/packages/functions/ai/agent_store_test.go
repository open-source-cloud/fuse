package ai

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A test set runs an agent for a workflow that the database does not know, so nothing of the run may
// reach the store of the engine.
func TestAgentRun_KeepsItsRunInTheStoreOfTheContext(t *testing.T) {
	// Arrange
	life := newAgentLife(finalAnswer("done"))
	engine, own := agents.NewMemoryStore(), agents.NewMemoryStore()
	fn := makeAgentFunction(llm.NewStaticRegistry(map[string]llm.Provider{"stub": life.model}, "stub"),
		&countingTools{life: life}, NopUsageRecorder{}, Options{Agents: engine, Refs: fixedRefs{}})
	input, err := workflow.NewFunctionInputWith(map[string]any{"input": "collect", "conversation": "c", "memory": "m"})
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", life.execID, "", input).WithContext(agents.WithStore(context.Background(), own))
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }

	// Act
	_, err = fn(execInfo)
	require.NoError(t, err)
	output := <-done

	// Assert
	require.Equal(t, workflow.FunctionSuccess, output.Status, output.Data)
	_, err = engine.FindSession(context.Background(), agents.RunSessionKey(life.execID))
	require.ErrorIs(t, err, agents.ErrSessionNotFound)
	_, err = own.FindSession(context.Background(), agents.RunSessionKey(life.execID))
	assert.NoError(t, err)
}

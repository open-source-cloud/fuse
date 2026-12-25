//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

const fnRand = "fuse/pkg/logic/rand"

// replaySchema makes a random number, so a step that runs again is told from a reused one.
func replaySchema(id string) fuse.Schema {
	return chain(id,
		step{"number", fnRand, inputs{"min": 1, "max": 1000000000}},
		step{"plus", fnSum, inputs{"values": from("number.rand")}},
		step{"total", fnSum, inputs{"values": from("plus.sum")}},
	)
}

// finish waits for an execution and returns its trace.
func finish(t *testing.T, c *fuse.Client, workflowID, status string) *fuse.ExecutionTrace {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	final, err := c.WaitForWorkflow(ctx, workflowID, 100*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, status, final.Status, "workflow %s", workflowID)
	trace, err := c.GetWorkflowTrace(ctx, workflowID)
	require.NoError(t, err)
	return trace
}

func trigger(t *testing.T, c *fuse.Client, schemaID string) string {
	t.Helper()
	started, err := c.TriggerWorkflow(context.Background(), fuse.TriggerWorkflowRequest{SchemaID: schemaID})
	require.NoError(t, err)
	return started.WorkflowID
}

func TestE2E_replay_startsFromAStep(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	ctx := context.Background()
	schema := replaySchema("replay-step")
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	source := trigger(t, c, schema.ID)
	original := output(t, finish(t, c, source, finished), "total")["sum"]

	plan, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{
		ReplayOptions: fuse.ReplayOptions{FromNode: "total"}, DryRun: true,
	})
	require.NoError(t, err)
	assert.Empty(t, plan.WorkflowID)
	assert.Equal(t, []string{"total"}, plan.Run)
	assert.ElementsMatch(t, []string{"start", "number", "plus"}, plan.Reused)

	same, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{ReplayOptions: fuse.ReplayOptions{FromNode: "total"}})
	require.NoError(t, err)
	assert.Equal(t, original, output(t, finish(t, c, same.WorkflowID, finished), "total")["sum"], "it used the saved result")
	status, err := c.GetWorkflow(ctx, same.WorkflowID)
	require.NoError(t, err)
	assert.Equal(t, source, status.ReplayOf)

	changed, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{ReplayOptions: fuse.ReplayOptions{
		FromNode: "total", Input: map[string]any{"values": []any{5, 6}},
	}})
	require.NoError(t, err)
	assert.InDelta(t, 11, output(t, finish(t, c, changed.WorkflowID, finished), "total")["sum"], 0)

	whole, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{})
	require.NoError(t, err)
	assert.NotEqual(t, original, output(t, finish(t, c, whole.WorkflowID, finished), "total")["sum"], "every step ran again")

	_, err = c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{ReplayOptions: fuse.ReplayOptions{FromNode: "missing"}})
	require.ErrorContains(t, err, "no step")
	_, err = c.ReplayWorkflow(ctx, "00000000-0000-0000-0000-000000000000", fuse.ReplayWorkflowRequest{})
	assert.True(t, fuse.IsNotFound(err), "%v", err)
}

func TestE2E_replay_runsOnANewerVersionOrTheOriginal(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	ctx := context.Background()
	schema := chain("replay-version", step{"total", fnSum, inputs{"values": []any{1, 1}}})
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	source := trigger(t, c, schema.ID)
	finish(t, c, source, finished)
	fixed := chain("replay-version", step{"total", fnSum, inputs{"values": []any{20, 22}}})
	_, err = c.UpsertSchema(ctx, schema.ID, fixed)
	require.NoError(t, err)

	for version, want := range map[string]float64{fuse.ReplayVersionActive: 42, fuse.ReplayVersionOriginal: 2} {
		replay, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{
			ReplayOptions: fuse.ReplayOptions{FromNode: "total", Version: version},
		})
		require.NoError(t, err)
		assert.InDelta(t, want, output(t, finish(t, c, replay.WorkflowID, finished), "total")["sum"], 0, version)
	}
}

func TestE2E_replay_checksADeclaredInput(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	ctx := context.Background()
	schema := chain("replay-typed", step{"total", fnSum, inputs{"values": from("start.numbers")}})
	schema.Input = &fuse.DataContract{Schema: json.RawMessage(
		`{"type":"object","required":["numbers"],"properties":{"numbers":{"type":"array","items":{"type":"integer"}}}}`)}
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	started, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID, Input: map[string]any{"numbers": []any{2, 3}}})
	require.NoError(t, err)
	finish(t, c, started.WorkflowID, finished)

	for _, opts := range []fuse.ReplayOptions{{}, {FromNode: "total"}} {
		replay, replayErr := c.ReplayWorkflow(ctx, started.WorkflowID, fuse.ReplayWorkflowRequest{ReplayOptions: opts})
		require.NoError(t, replayErr)
		assert.InDelta(t, 5, output(t, finish(t, c, replay.WorkflowID, finished), "total")["sum"], 0)
	}

	_, err = c.ReplayWorkflow(ctx, started.WorkflowID, fuse.ReplayWorkflowRequest{ReplayOptions: fuse.ReplayOptions{
		Input: map[string]any{"numbers": "many"},
	}})
	require.ErrorContains(t, err, "the input does not fit the workflow: numbers: ")
}

func TestE2E_replay_batchFixesFailedExecutions(t *testing.T) {
	t.Parallel()
	const executions = 12
	c := featureClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// A new schema on every run, because the batch selects by schema.
	id := "replay-batch-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	broken := chain(id,
		step{"number", fnRand, inputs{"min": 1, "max": 1000000000}},
		step{"send", fnFail, inputs{"failCount": 100}},
	)
	_, err := c.UpsertSchema(ctx, broken.ID, broken)
	require.NoError(t, err)
	numbers := map[string]any{}
	sources := make([]string, 0, executions)
	for range executions {
		sources = append(sources, trigger(t, c, broken.ID))
	}
	for _, source := range sources {
		numbers[source] = output(t, finish(t, c, source, fuse.StateError), "number")["rand"]
	}
	fixed := chain(id,
		step{"number", fnRand, inputs{"min": 1, "max": 1000000000}},
		step{"send", fnSum, inputs{"values": from("number.rand")}},
	)
	_, err = c.UpsertSchema(ctx, broken.ID, fixed)
	require.NoError(t, err)

	req := fuse.ReplayBatchRequest{
		SchemaID: broken.ID, Status: fuse.StateError,
		ReplayOptions: fuse.ReplayOptions{FromFailed: true}, IdempotencyKey: id,
	}
	created, err := c.CreateReplayBatch(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, executions, created.Selected)
	again, err := c.CreateReplayBatch(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, created.BatchID, again.BatchID, "the same key starts one batch")

	var batch *fuse.ReplayBatch
	require.Eventually(t, func() bool {
		batch, err = c.GetReplayBatch(ctx, created.BatchID, 0)
		return err == nil && batch.State != "running"
	}, timeout, 200*time.Millisecond)
	assert.Equal(t, finished, batch.State)
	assert.Equal(t, fuse.ReplayBatchCounts{Finished: executions}, batch.Counts)
	require.Len(t, batch.Items, executions)
	seen := map[string]bool{}
	for _, item := range batch.Items {
		assert.False(t, seen[item.WorkflowID], "one replay each")
		seen[item.WorkflowID] = true
		trace, err := c.GetWorkflowTrace(ctx, item.WorkflowID)
		require.NoError(t, err)
		assert.Equal(t, numbers[item.SourceWorkflowID], output(t, trace, "send")["sum"])
	}

	list, err := c.ListExecutions(ctx, broken.ID, fuse.ListExecutionsOptions{Size: 100})
	require.NoError(t, err)
	assert.Equal(t, 2*executions, list.Total, "each execution was replayed once")
}

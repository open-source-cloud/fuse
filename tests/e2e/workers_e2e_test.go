//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func sdkClient(t *testing.T, hc *http.Client, base string) *fuse.Client {
	t.Helper()
	c, err := fuse.NewClient(base, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	return c
}

// deletePackageAfter deletes a package of a test when the test ends, with the workflows that use it, so
// that the suite leaves none on a server that stays.
func deletePackageAfter(t *testing.T, c *fuse.Client, packageID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background() // the one of the test has ended
		assert.EventuallyWithT(t, func(collect *assert.CollectT) {
			_, err := c.DeletePackage(ctx, packageID)
			var refused *fuse.APIError
			if errors.As(err, &refused) && refused.Code == fuse.CodePackageInUse {
				for _, schemaID := range refused.Fields {
					_, _ = c.DeleteSchema(ctx, schemaID, true)
				}
			}
			assert.NoError(collect, err)
		}, 30*time.Second, 200*time.Millisecond, "package %s stays on the server", packageID)
	})
}

// workerPackage registers a package of its own for a test, with one function that workers take, and a
// workflow that gives it an input and prints what it answers.
func workerPackage(t *testing.T, c *fuse.Client, node fuse.Node, input ...fuse.InputMapping) (packageID, schemaID string) {
	t.Helper()
	packageID = "e2e/worker-" + uuid.NewString()[:8]
	params := make([]fuse.Parameter, 0, len(input))
	for _, m := range input {
		params = append(params, fuse.Parameter{Name: m.MapTo, Type: "string"})
	}
	_, err := c.RegisterPackage(t.Context(), packageID, fuse.Package{ID: packageID, Functions: []fuse.Function{{
		ID: "greet",
		Metadata: fuse.FunctionMetadata{
			Transport: fuse.TransportPull,
			Input:     fuse.InputMetadata{Parameters: params},
			Output:    fuse.OutputMetadata{Parameters: []fuse.Parameter{{Name: "text", Type: "string"}}},
		},
	}}})
	require.NoError(t, err)
	deletePackageAfter(t, c, packageID)

	schemaID = "e2e-worker-" + uuid.NewString()[:8]
	node.ID, node.Function = "greet", packageID+"/greet"
	_, err = c.UpsertSchema(t.Context(), schemaID, fuse.Schema{
		ID: schemaID, Name: "worker",
		Nodes: []fuse.Node{{ID: "start", Function: "fuse/pkg/debug/nil"}, node, {ID: "print", Function: "fuse/pkg/debug/print"}},
		Edges: []fuse.Edge{
			{ID: "e1", From: "start", To: "greet", Input: input},
			{ID: "e2", From: "greet", To: "print", Input: []fuse.InputMapping{{Source: fuse.SourceFlow, Variable: "greet.text", MapTo: "message"}}},
		},
	})
	require.NoError(t, err)
	return packageID, schemaID
}

func constantInput(name, value string) fuse.InputMapping {
	return fuse.InputMapping{Source: fuse.SourceSchema, Value: value, MapTo: name}
}

func runSchema(t *testing.T, c *fuse.Client, schemaID string) string {
	t.Helper()
	run, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: schemaID})
	require.NoError(t, err)
	return run.WorkflowID
}

func waitForEnd(t *testing.T, c *fuse.Client, workflowID string) *fuse.WorkflowStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), DefaultStatusTimeout)
	defer cancel()
	status, err := c.WaitForWorkflow(ctx, workflowID, StatusPollInterval)
	require.NoError(t, err)
	return status
}

// takeOne takes a step as a program without the SDK would.
func takeOne(t *testing.T, c *fuse.Client, packageID, lease string) fuse.WorkerTask {
	t.Helper()
	var taken *fuse.TakeWorkerTasksResponse
	require.Eventually(t, func() bool {
		var err error
		taken, err = c.TakeWorkerTasks(t.Context(), fuse.TakeWorkerTasksRequest{PackageID: packageID, Wait: "5s", Lease: lease})
		require.NoError(t, err)
		return len(taken.Tasks) == 1
	}, 20*time.Second, 10*time.Millisecond)
	return taken.Tasks[0]
}

func startWorker(t *testing.T, w *fuse.Worker) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		assert.NoError(t, <-done)
	})
}

// TestE2E_Workers_DoEachStepOnce runs two workers against many executions.
func TestE2E_Workers_DoEachStepOnce(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c := sdkClient(t, hc, base)
	const runs = 20
	credential := "e2e-worker-" + uuid.NewString()[:8]
	_, err := c.UpsertCredential(t.Context(), credential, "", fuse.UpsertCredentialRequest{
		Type: "generic", Fields: map[string]string{"token": "s3cret-token"},
	})
	require.NoError(t, err)
	packageID, schemaID := workerPackage(t, c, fuse.Node{},
		constantInput("name", "Ana"), constantInput("token", "Bearer {{credential:"+credential+".token}}"))

	var mu sync.Mutex
	done := make(map[string]int)
	for range 2 {
		w := c.NewWorker(packageID, fuse.WorkerOptions{Concurrency: 4})
		w.Handle("greet", func(_ context.Context, task *fuse.Task) (map[string]any, error) {
			mu.Lock()
			done[task.ExecID]++
			mu.Unlock()
			assert.Equal(t, "Bearer s3cret-token", task.Input["token"])
			return map[string]any{"text": "Hello " + task.Input["name"].(string)}, nil
		})
		startWorker(t, w)
	}
	ids := make([]string, runs)
	for i := range ids {
		ids[i] = runSchema(t, c, schemaID)
	}

	for _, id := range ids {
		status := waitForEnd(t, c, id)
		require.Equal(t, fuse.StateFinished, status.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, done, runs)
	for execID, times := range done {
		assert.Equal(t, 1, times, execID)
	}
	trace, err := c.GetWorkflowTrace(t.Context(), ids[0])
	require.NoError(t, err)
	for _, step := range trace.Steps {
		assert.NotContains(t, fmt.Sprint(step.Input), "s3cret-token")
	}
}

// TestE2E_Workers_StepOfADeadWorker checks that another worker gets the step, and that the first one
// cannot answer for it any more.
func TestE2E_Workers_StepOfADeadWorker(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c := sdkClient(t, hc, base)
	packageID, schemaID := workerPackage(t, c, fuse.Node{}, constantInput("name", "Ana"))
	id := runSchema(t, c, schemaID)

	dead := takeOne(t, c, packageID, "1s")
	next := takeOne(t, c, packageID, "1m")
	assert.Equal(t, dead.ExecID, next.ExecID)
	assert.Equal(t, 2, next.Delivery)

	err := c.SendWorkerResult(t.Context(), dead.TaskID, fuse.WorkerResultRequest{LeaseToken: dead.LeaseToken, Data: map[string]any{"text": "late"}})
	assert.True(t, fuse.IsLeaseLost(err), "%v", err)
	result := fuse.WorkerResultRequest{LeaseToken: next.LeaseToken, Data: map[string]any{"text": "in time"}}
	for range 3 {
		require.NoError(t, c.SendWorkerResult(t.Context(), next.TaskID, result), "the same result can be sent again")
	}

	status := waitForEnd(t, c, id)
	assert.Equal(t, fuse.StateFinished, status.Status)
	trace, err := c.GetWorkflowTrace(t.Context(), id)
	require.NoError(t, err)
	assert.Len(t, trace.Steps, 3, "the workflow went on once")
}

// TestE2E_Workers_TimeoutThenRetry lets the node time out while a worker has the step.
func TestE2E_Workers_TimeoutThenRetry(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c := sdkClient(t, hc, base)
	packageID, schemaID := workerPackage(t, c, fuse.Node{
		Timeout: &fuse.NodeTimeout{Execution: "2s"},
		Retry:   &fuse.RetryPolicy{MaxAttempts: 1, Backoff: fuse.Backoff{Type: "fixed", InitialInterval: "100ms", MaxInterval: "1s"}},
	}, constantInput("name", "Ana"))
	id := runSchema(t, c, schemaID)

	slow := takeOne(t, c, packageID, "1m")
	retry := takeOne(t, c, packageID, "1m")
	assert.Equal(t, slow.ExecID, retry.ExecID)
	assert.Equal(t, 0, slow.Retry)
	assert.Equal(t, 1, retry.Retry)
	_, err := c.HeartbeatWorkerTask(t.Context(), slow.TaskID, fuse.WorkerHeartbeatRequest{LeaseToken: slow.LeaseToken})
	assert.True(t, fuse.IsLeaseLost(err) || fuse.IsNotFound(err), "%v", err)

	// Nobody answers the retry either, so the node times out for good.
	status := waitForEnd(t, c, id)
	assert.Equal(t, fuse.StateError, status.Status)
}

func TestE2E_Workers_HandlerErrorFailsTheStep(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c := sdkClient(t, hc, base)
	packageID, schemaID := workerPackage(t, c, fuse.Node{}, constantInput("name", "Ana"))
	w := c.NewWorker(packageID, fuse.WorkerOptions{})
	w.Handle("greet", func(context.Context, *fuse.Task) (map[string]any, error) {
		return nil, errors.New("the database of the company is closed")
	})
	startWorker(t, w)

	id := runSchema(t, c, schemaID)

	assert.Equal(t, fuse.StateError, waitForEnd(t, c, id).Status)
	result, err := c.GetWorkflowResult(t.Context(), id, 0)
	require.NoError(t, err)
	assert.Contains(t, result.Error, "the database of the company is closed")
}

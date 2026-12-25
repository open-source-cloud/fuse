//go:build e2e && e2e_multinode

package e2e

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// TestMultiNode_WorkersOnEveryNode starts executions on every node with a worker connected to each, so
// most steps are taken and answered on a node that does not run the workflow.
func TestMultiNode_WorkersOnEveryNode(t *testing.T) {
	hc, nodes := healthyNodes(t)
	const runs = 30
	packageID, schemaID := workerPackage(t, sdkClient(t, hc, nodes[0]), fuse.Node{}, constantInput("name", "Ana"))
	var mu sync.Mutex
	done := make(map[string]int)
	for _, node := range nodes {
		w := sdkClient(t, hc, node).NewWorker(packageID, fuse.WorkerOptions{Concurrency: 3})
		w.Handle("greet", func(_ context.Context, task *fuse.Task) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			done[task.ExecID]++
			return map[string]any{"text": "ok"}, nil
		})
		startWorker(t, w)
	}

	ids := make([]string, runs)
	for i := range ids {
		c := sdkClient(t, hc, nodes[i%len(nodes)])
		require.Eventually(t, func() bool {
			// Another node may not have the new package yet.
			_, err := c.GetPackage(t.Context(), packageID)
			return err == nil
		}, replicaBudget, StatusPollInterval)
		ids[i] = runSchema(t, c, schemaID)
	}

	for i, id := range ids {
		assert.Equal(t, fuse.StateFinished, waitForEnd(t, sdkClient(t, hc, nodes[(i+1)%len(nodes)]), id).Status)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, done, runs)
	for execID, times := range done {
		assert.Equal(t, 1, times, execID)
	}
}

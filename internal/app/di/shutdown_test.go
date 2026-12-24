package di

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingClaims struct {
	repositories.ClaimRepository
	calls []string
}

func (r *recordingClaims) ReleaseWorkflows(nodeID string) error {
	r.calls = append(r.calls, "release "+nodeID)
	return nil
}

func (r *recordingClaims) RemoveNodes(nodeIDs []string) error {
	r.calls = append(r.calls, "remove "+nodeIDs[0])
	return nil
}

type stuckNode struct{ release chan struct{} }

func (n stuckNode) Stop() { <-n.release }

func TestLeaveCluster_ReleasesWorkflowsThenForgetsTheNode(t *testing.T) {
	claims := &recordingClaims{}

	require.NoError(t, leaveCluster(config.HAConfig{Enabled: true, NodeID: "node-1"}, claims))

	assert.Equal(t, []string{"release node-1", "remove node-1"}, claims.calls)
}

func TestLeaveCluster_DoesNothingWithoutHA(t *testing.T) {
	claims := &recordingClaims{}

	require.NoError(t, leaveCluster(config.HAConfig{NodeID: "node-1"}, claims))

	assert.Empty(t, claims.calls)
}

func TestStopNode_GivesUpWhenTheContextEnds(t *testing.T) {
	node := stuckNode{release: make(chan struct{})}
	defer close(node.release)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	assert.ErrorIs(t, stopNode(ctx, node), context.Canceled)
}

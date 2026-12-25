package di

import (
	"context"
	"errors"
	"fmt"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"go.uber.org/fx"
)

// stopNodeOnStop ends the actors and hands this node's workflows over while the database pool is
// still open. Hooks run in reverse order and the node is created after the pool. An actor's
// Terminate callback is too late for this: ergo does not wait for it.
func stopNodeOnStop(lc fx.Lifecycle, node gen.Node, cfg *config.Config, claims repositories.ClaimRepository, tracker *activity.Tracker) {
	lc.Append(fx.Hook{OnStop: func(ctx context.Context) error {
		tracker.Stop()
		if err := stopNode(ctx, node); err != nil {
			return err
		}
		return leaveCluster(cfg.HA, claims)
	}})
}

func stopNode(ctx context.Context, node interface{ Stop() }) error {
	stopped := make(chan struct{})
	go func() {
		node.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("actors did not stop in time: %w", ctx.Err())
	}
}

// leaveCluster lets another node take over at once instead of waiting for the lease.
func leaveCluster(ha config.HAConfig, claims repositories.ClaimRepository) error {
	if !ha.Enabled {
		return nil
	}
	nodeID := ha.EffectiveNodeID()
	return errors.Join(claims.ReleaseWorkflows(nodeID), claims.RemoveNodes([]string{nodeID}))
}

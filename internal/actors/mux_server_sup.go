package actors

import (
	"fmt"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
)

// MuxServerSupFactory is a factory for creating MuxServerSup actors
type MuxServerSupFactory ActorFactory[*MuxServerSup]

// NewMuxServerSupFactory creates a new MuxServerSupFactory
func NewMuxServerSupFactory(muxServer *MuxServerFactory, workers *Workers) *MuxServerSupFactory {
	return &MuxServerSupFactory{
		Factory: func() gen.ProcessBehavior {
			return &MuxServerSup{
				muxServer: muxServer,
				workers:   workers,
			}
		},
	}
}

// MuxServerSup is a supervisor actor for the MuxServer actor
type MuxServerSup struct {
	act.Supervisor
	muxServer *MuxServerFactory
	workers   *Workers
}

// Init initializes the MuxServerSup actor
func (m *MuxServerSup) Init(_ ...any) (act.SupervisorSpec, error) {
	m.Log().Info("starting mux server supervisor")

	// Worker pools must start before mux_server: WebHandler meta processes Send to pool names by atom,
	// and those processes must already be registered or HTTP returns "unknown process" (ergo meta/web_handler.go).
	children := make([]act.SupervisorChildSpec, 0, 1+len(m.workers.GetAll()))

	for _, worker := range m.workers.GetAll() {
		workerFactory, ok := m.workers.GetFactory(string(worker.Name))
		if !ok {
			return act.SupervisorSpec{}, fmt.Errorf("mux: worker factory not found for %s", worker.Name)
		}
		// Creates the worker pool dynamically based on the worker name and pool config
		pool := NewMuxWorkerPool(workerFactory, worker.PoolConfig)
		children = append(children, act.SupervisorChildSpec{
			Name:    worker.PoolConfig.Name,
			Factory: pool.Factory,
		})
		m.Log().Debug("added worker pool worker=%s pool=%s", worker.Name, worker.PoolConfig.Name)
	}

	children = append(children, act.SupervisorChildSpec{
		Name:    actornames.MuxServerName,
		Factory: m.muxServer.Factory,
	})

	spec := act.SupervisorSpec{
		Type:     act.SupervisorTypeOneForOne,
		Children: children,
		Restart: act.SupervisorRestart{
			Strategy:  act.SupervisorStrategyTransient,
			Intensity: 2, // How big bursts of restarts you want to tolerate.
			Period:    5, // In seconds.
		},
		EnableHandleChild:   false,
		DisableAutoShutdown: true,
	}

	m.Log().Info("started mux server supervisor")

	return spec, nil
}

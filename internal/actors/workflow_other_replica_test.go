package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type storedSignals struct {
	repositories.SignalRepository
	all []*signals.Signal
}

func (s *storedSignals) Enqueue(sig *signals.Signal) (bool, error) {
	s.all = append(s.all, sig)
	return true, nil
}

// elsewhereProcess is a replica that does not run the workflow a message is for.
type elsewhereProcess struct {
	subwfProcess
}

func (p *elsewhereProcess) Send(any, any) error { return gen.ErrProcessUnknown }

func TestWorkflowSupervisor_CancelIsStoredForTheReplicaThatRunsTheWorkflow(t *testing.T) {
	tests := []struct {
		name  string
		state internalworkflow.State
		want  int
	}{
		{name: "sleeping elsewhere", state: internalworkflow.StateSleeping, want: 1},
		{name: "already finished", state: internalworkflow.StateFinished, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := repositories.NewMemoryWorkflowRepository()
			wf := internalworkflow.New(workflow.NewID(), subwfChildGraph(t), "default")
			wf.SetState(tt.state)
			require.NoError(t, repo.Save(wf))
			store := &storedSignals{}
			sup := &WorkflowSupervisor{
				config:             &config.Config{},
				workflowRepository: repo,
				signalStore:        store,
				tracker:            activity.NewTracker(&config.Config{}),
				slots:              repositories.NewMemorySlotRepository(),
				debounces:          repositories.NewMemoryDebounceRepository(),
			}
			sup.Process = &elsewhereProcess{subwfProcess{log: &subwfLog{}}}

			err := sup.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(wf.ID(), "test"))

			require.NoError(t, err)
			require.Len(t, store.all, tt.want)
			if tt.want > 0 {
				assert.Equal(t, signals.KindCancel, store.all[0].Kind)
				assert.Equal(t, wf.ID(), store.all[0].WorkflowID)
			}
		})
	}
}

func TestWorkflowHandler_ChildResultIsStoredWhenTheParentIsNotHere(t *testing.T) {
	handler, spy := newTerminalHandler(t)
	require.NoError(t, spy.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{
		ParentWorkflowID: "parent", ParentThreadID: 1, ParentExecID: workflow.NewExecID(1),
		ChildWorkflowID: handler.workflow.ID(), ChildSchemaID: subwfChildSchemaID,
	}))
	store := &storedSignals{}
	handler.signalStore = store
	handler.Process = &elsewhereProcess{subwfProcess{log: &subwfLog{}}}

	handler.notifyParentIfSubWorkflow()

	require.Len(t, store.all, 1)
	assert.Equal(t, signals.KindSubWorkflowCompleted, store.all[0].Kind)
	assert.Equal(t, workflow.ID("parent"), store.all[0].WorkflowID)
}

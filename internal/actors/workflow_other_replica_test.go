package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"ergo.services/ergo/lib"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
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

// stoppingProcess is a replica where the handler of the workflow is gone and its instance is not yet.
type stoppingProcess struct {
	elsewhereProcess
	later []any
}

func (*stoppingProcess) PID() gen.PID { return gen.PID{} }

func (p *stoppingProcess) SendAfter(_ any, message any, _ time.Duration) (gen.CancelFunc, error) {
	p.later = append(p.later, message)
	return func() bool { return true }, nil
}

func TestWorkflowSupervisor_CancelWaitsForAnInstanceThatIsStopping(t *testing.T) {
	// Arrange
	repo := repositories.NewMemoryWorkflowRepository()
	wf := internalworkflow.New(workflow.NewID(), subwfChildGraph(t), "default")
	wf.SetState(internalworkflow.StateSleeping)
	require.NoError(t, repo.Save(wf))
	store := &storedSignals{}
	process := &stoppingProcess{elsewhereProcess: elsewhereProcess{subwfProcess{log: &subwfLog{}}}}
	instance := gen.PID{ID: 1}
	sup := &WorkflowSupervisor{
		config:             &config.Config{},
		workflowRepository: repo,
		signalStore:        store,
		tracker:            activity.NewTracker(&config.Config{}),
		slots:              repositories.NewMemorySlotRepository(),
		debounces:          repositories.NewMemoryDebounceRepository(),
		workflowActors:     map[workflow.ID]gen.PID{wf.ID(): instance},
		workflowsByPID:     map[gen.PID]workflow.ID{instance: wf.ID()},
	}
	sup.Process = process

	// Act and assert
	require.NoError(t, sup.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(wf.ID(), "test")))
	assert.Empty(t, store.all, "the instance is not gone yet")
	require.Len(t, process.later, 1)

	require.NoError(t, sup.HandleChildTerminate("instance", instance, gen.TerminateReasonNormal))
	require.NoError(t, sup.HandleMessage(gen.PID{}, process.later[0]))
	require.Len(t, store.all, 1)
	assert.Equal(t, signals.KindCancel, store.all[0].Kind)
	assert.Len(t, process.later, 1)
}

func TestWorkflowSupervisor_CancelDoesNotWaitForever(t *testing.T) {
	process := &stoppingProcess{elsewhereProcess: elsewhereProcess{subwfProcess{log: &subwfLog{}}}}
	sup := &WorkflowSupervisor{workflowActors: map[workflow.ID]gen.PID{"wf": {}}}
	sup.Process = process

	assert.False(t, sup.waitForStop("wf", messaging.Message{}, admittedMaxAttempts))
	assert.Empty(t, process.later)
}

func TestWorkflowHandler_PassesOnWhatItDidNotReadBeforeItEnded(t *testing.T) {
	// Arrange
	handler, _ := newTerminalHandler(t)
	process := &subwfProcess{log: &subwfLog{}}
	handler.Process = process
	cancel := messaging.NewCancelWorkflowMessage(handler.workflow.ID(), "test")
	unread := lib.NewQueueMPSC()
	unread.Push(&gen.MailboxMessage{Message: startWorkflowMsg{}})
	unread.Push(&gen.MailboxMessage{Message: messaging.Message{Type: messaging.Timeout}})
	unread.Push(&gen.MailboxMessage{Message: cancel})
	unread.Push(&gen.MailboxMessage{Message: messaging.Message{Type: messaging.RetryNode}})

	// Act
	handler.passOnUnread(unread)

	// Assert
	supervisor := gen.Atom(actornames.WorkflowSupervisorName)
	assert.Equal(t, []subwfSent{
		{to: supervisor, message: cancel},
		{to: supervisor, message: messaging.Message{Type: messaging.RetryNode}},
	}, process.sent)
}

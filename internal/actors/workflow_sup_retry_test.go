package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

type retryProcess struct {
	subwfProcess
	later []any
}

func (*retryProcess) PID() gen.PID { return gen.PID{} }

func (p *retryProcess) SendAfter(_ any, message any, _ time.Duration) (gen.CancelFunc, error) {
	p.later = append(p.later, message)
	return func() bool { return true }, nil
}

// The client was told that the workflow was accepted before its processes started.
func TestWorkflowSupervisor_RetryStart_KeepsTheTriggerUntilTheLastAttempt(t *testing.T) {
	process := &retryProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	a := &WorkflowSupervisor{queuedTriggers: map[workflow.ID]struct{}{}}
	a.Process = process
	trigger := requeuedTrigger{message: messaging.NewTriggerWorkflowMessage("schema", "wf-1")}

	a.retryStart("wf-1", trigger)

	trigger.failedStarts = 1
	assert.Equal(t, []any{trigger}, process.later)
	assert.Contains(t, a.queuedTriggers, workflow.ID("wf-1"), "a second trigger for it is a duplicate")

	trigger.failedStarts = maxStartAttempts - 1
	a.retryStart("wf-1", trigger)
	assert.Len(t, process.later, 1, "it gives up in the end")
}

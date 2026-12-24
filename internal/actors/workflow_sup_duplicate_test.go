package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Going on to the schema or to StartChild panics here, since this supervisor was never initialized.
func TestWorkflowSupervisor_HandleTrigger_DropsADuplicate(t *testing.T) {
	a := &WorkflowSupervisor{workflowActors: map[workflow.ID]gen.PID{"running": {}}}
	a.Process = &subwfProcess{log: &subwfLog{}}

	a.handleTrigger(messaging.NewTriggerWorkflowMessage("schema", "running"), nil)

	assert.Len(t, a.workflowActors, 1)

	a.queuedTriggers = map[workflow.ID]struct{}{"retried": {}}
	a.handleTrigger(messaging.NewTriggerWorkflowMessage("schema", "retried"), nil)
	assert.Len(t, a.workflowActors, 1, "the other try of it is still to come")
}

func TestWorkflowSupervisor_StartAdmitted_WaitsForTheEarlierInstance(t *testing.T) {
	process := &cleanerProcess{claimProcess: claimProcess{log: &claimLog{}}}
	a := &WorkflowSupervisor{workflowActors: map[workflow.ID]gen.PID{"stopping": {}}}
	a.Process = process

	a.startAdmitted(admittedWorkflow{schemaID: "schema", workflowID: "stopping"})
	require.Equal(t, admittedWorkflow{schemaID: "schema", workflowID: "stopping", attempt: 1}, process.scheduled)

	process.scheduled = nil
	a.startAdmitted(admittedWorkflow{schemaID: "schema", workflowID: "stopping", attempt: admittedMaxAttempts})
	assert.Nil(t, process.scheduled, "it does not try forever")
}

package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

// A trigger from cron, a queue or a sub-workflow can still name a schema that is not there.
// Going on to StartChild panics here, since this supervisor was never initialized.
func TestWorkflowSupervisor_HandleTrigger_DropsMissingSchema(t *testing.T) {
	a := &WorkflowSupervisor{
		graphService:   services.NewGraphService(repositories.NewMemoryGraphRepository(), nil, nil),
		workflowActors: map[workflow.ID]gen.PID{},
		releaseMap:     map[workflow.ID]func(){},
		queuedTriggers: map[workflow.ID]struct{}{"wf-1": {}},
	}
	a.Process = &subwfProcess{log: &subwfLog{}}

	a.handleTrigger(messaging.NewTriggerWorkflowMessage("does-not-exist", "wf-1"), &requeuedTrigger{})

	assert.Empty(t, a.workflowActors)
	assert.Empty(t, a.queuedTriggers)
}

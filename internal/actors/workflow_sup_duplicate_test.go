package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

func TestWorkflowSupervisor_IsDuplicateTrigger(t *testing.T) {
	a := &WorkflowSupervisor{
		workflowActors: map[workflow.ID]gen.PID{"running": {}},
		releaseMap:     map[workflow.ID]func(){"slotted": func() {}},
	}

	assert.True(t, a.isDuplicateTrigger("running"), "an instance already runs on this node")
	assert.True(t, a.isDuplicateTrigger("slotted"), "a concurrency slot is already held for it")
	assert.False(t, a.isDuplicateTrigger("new"))
}

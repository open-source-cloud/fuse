package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

func TestWorkflowSupervisor_DuplicateReason(t *testing.T) {
	a := &WorkflowSupervisor{
		workflowActors: map[workflow.ID]gen.PID{"running": {}},
		releaseMap:     map[workflow.ID]func(){"slotted": func() {}},
		queuedTriggers: map[workflow.ID]struct{}{"queued": {}},
	}
	tests := []struct {
		name     string
		id       workflow.ID
		requeued bool
		drop     bool
	}{
		{name: "an instance already runs on this node", id: "running", drop: true},
		{name: "a concurrency slot is already held for it", id: "slotted", drop: true},
		{name: "a new trigger while one waits for a slot", id: "queued", drop: true},
		{name: "the waiting trigger itself retries", id: "queued", requeued: true},
		{name: "a new workflow", id: "new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.drop, a.duplicateReason(tt.id, tt.requeued) != "")
		})
	}
}

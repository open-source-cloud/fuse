package actors

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// restartingDatabase does not answer the first saves of a workflow.
type restartingDatabase struct {
	repositories.WorkflowRepository
	err         error
	left, calls int
}

func (d *restartingDatabase) Save(wf *internalworkflow.Workflow) error {
	d.calls++
	if d.left > 0 {
		d.left--
		return d.err
	}
	return d.WorkflowRepository.Save(wf)
}

func TestWorkflowHandler_DatabaseRestarts_TheEndIsStored(t *testing.T) {
	unavailable := fmt.Errorf("save: %w", repositories.ErrUnavailable)
	tests := []struct {
		name   string
		err    error
		lease  time.Duration
		calls  int
		stored bool
	}{
		{name: "back in time", err: unavailable, lease: time.Minute, calls: 3, stored: true},
		{name: "another node may have it", err: unavailable, lease: time.Millisecond, calls: 1},
		{name: "refused", err: assert.AnError, lease: time.Minute, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, spy := newTerminalHandler(t)
			database := &restartingDatabase{WorkflowRepository: spy.WorkflowRepository, err: tt.err, left: 2}
			handler.workflowRepository = database
			handler.config.HA.LeaseTimeout = tt.lease

			// Act
			handler.completeWithError("", "boom")

			// Assert
			assert.Equal(t, tt.calls, database.calls)
			stored, err := spy.Get(handler.workflow.ID().String())
			if !tt.stored {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, internalworkflow.StateError, stored.State())
		})
	}
}

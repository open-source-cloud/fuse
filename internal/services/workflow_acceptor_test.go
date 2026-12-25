package services_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// idFrom is a workflow ID made some time ago.
func idFrom(t *testing.T, ago time.Duration) workflow.ID {
	t.Helper()
	id, err := uuid.NewV7()
	require.NoError(t, err)
	ms := time.Now().Add(-ago).UnixMilli()
	for i := range 6 {
		id[i] = byte(ms >> (8 * (5 - i)))
	}
	return workflow.ID(id.String())
}

func TestWorkflowAcceptor_Accepted_ARunThatMayBeDeletedDoesNotRunAgain(t *testing.T) {
	for name, tt := range map[string]struct {
		retention time.Duration
		id        workflow.ID
		want      bool
	}{
		"new and not saved":                {time.Hour, idFrom(t, time.Minute), false},
		"older than the retention":         {time.Hour, idFrom(t, 2*time.Hour), true},
		"old, and nothing is ever deleted": {0, idFrom(t, 2*time.Hour), false},
		"an ID without a date":             {0, "custom", true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Retention: config.RetentionConfig{Period: tt.retention}}
			acceptor := services.NewWorkflowAcceptor(cfg, nil, repositories.NewMemoryWorkflowRepository(), nil)

			assert.Equal(t, tt.want, acceptor.Accepted(tt.id))
		})
	}
}

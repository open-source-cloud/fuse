package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestGraphSchema_CheckDebounce(t *testing.T) {
	tests := []struct {
		name, schema, wantErr string
	}{
		{name: "no debounce", schema: `{}`},
		{name: "only a wait", schema: `{"debounce": {"wait": "30s"}}`},
		{name: "all of it", schema: `{"debounce": {"key": "input.orderId", "wait": "30s", "maxWait": "5m"}}`},
		{name: "on a webhook", schema: `{"debounce": {"wait": "30s"}, "triggerConfig": {"type": "webhook", "webhook": {"path": "/a"}}}`},
		{name: "with chat switched off", schema: `{"debounce": {"wait": "30s"}, "chat": {"enabled": false}}`},
		{name: "no wait", schema: `{"debounce": {"key": "input.orderId"}}`, wantErr: "debounce.wait"},
		{name: "a wait too long", schema: `{"debounce": {"wait": "25h"}}`, wantErr: "debounce.wait"},
		{name: "a maximum below the wait", schema: `{"debounce": {"wait": "30s", "maxWait": "10s"}}`, wantErr: "debounce.maxWait"},
		{name: "a maximum too long", schema: `{"debounce": {"wait": "30s", "maxWait": "169h"}}`, wantErr: "debounce.maxWait"},
		{name: "not an expression", schema: `{"debounce": {"wait": "30s", "key": "input."}}`, wantErr: "debounce.key"},
		{name: "chat", schema: `{"debounce": {"wait": "30s"}, "chat": {"enabled": true}}`, wantErr: "chat"},
		{name: "a2a", schema: `{"debounce": {"wait": "30s"}, "a2a": {"enabled": true}}`, wantErr: "a2a"},
		{name: "cron", schema: `{"debounce": {"wait": "30s"}, "triggerConfig": {"type": "cron"}}`, wantErr: "cron"},
		{name: "a webhook with a reply", schema: `{"debounce": {"wait": "30s"}, "triggerConfig": {"type": "webhook", "webhook": {"path": "/a", "reply": {}}}}`, wantErr: "replies"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var schema GraphSchema
			require.NoError(t, json.Unmarshal([]byte(tt.schema), &schema))

			err := schema.CheckDebounce()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidQueueing)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestDebounceConfig_Limit(t *testing.T) {
	minute := FlexibleDuration(time.Minute)
	assert.Equal(t, 10*time.Minute, (&DebounceConfig{Wait: minute}).Limit(), "ten times the wait")
	assert.Equal(t, 2*time.Minute, (&DebounceConfig{Wait: minute, MaxWait: 2 * minute}).Limit())
	assert.Equal(t, maxDebounceMaxWait, (&DebounceConfig{Wait: FlexibleDuration(24 * time.Hour)}).Limit())
}

func TestGraphSchema_CheckPriority(t *testing.T) {
	schema := func(priority string) *GraphSchema {
		return &GraphSchema{Concurrency: &pkgworkflow.ConcurrencyConfig{Limit: 1, Priority: priority}}
	}
	assert.NoError(t, (&GraphSchema{}).CheckPriority())
	assert.NoError(t, schema("").CheckPriority())
	assert.NoError(t, schema(`input.plan == "paid" ? 10 : 0`).CheckPriority())
	assert.ErrorIs(t, schema("input.plan ==").CheckPriority(), ErrInvalidQueueing)
}

func TestGraphSchema_Clone_CopiesDebounce(t *testing.T) {
	original := GraphSchema{Debounce: &DebounceConfig{Key: "input.a"}}
	clone := original.Clone()
	original.Debounce.Key = "input.b"
	assert.Equal(t, "input.a", clone.Debounce.Key)
}

func TestCheckSchema_Queueing(t *testing.T) {
	problems, err := CheckSchema("s", []byte(`{"id": "s", "name": "s", "concurrency": {"limit": 1, "priority": "("}, "debounce": {"wait": "1ms"}}`), SchemaLookups{})
	require.NoError(t, err)
	var paths []string
	for _, p := range problems {
		if p.Code == ProblemInvalidQueueing {
			paths = append(paths, p.Path)
		}
	}
	assert.Equal(t, []string{"concurrency.priority", "debounce"}, paths)
}

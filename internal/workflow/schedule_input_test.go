package workflow

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCronConfig_InputFor(t *testing.T) {
	saoPaulo, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	input := map[string]any{
		"date":   "{{schedule.date}}",
		"text":   "from {{ schedule.time }} on",
		"nested": map[string]any{"list": []any{"{{schedule.date}}", 3}},
		"other":  "{{secret:TOKEN}}",
		"n":      7,
	}
	cfg := &CronConfig{Input: input}

	got := cfg.InputFor(time.Date(2026, 12, 24, 1, 30, 0, 0, time.UTC).In(saoPaulo))

	assert.Equal(t, map[string]any{
		"date":   "2026-12-23",
		"text":   "from 2026-12-23T22:30:00-03:00 on",
		"nested": map[string]any{"list": []any{"2026-12-23", 3}},
		"other":  "{{secret:TOKEN}}",
		"n":      7,
	}, got)
	assert.Equal(t, "{{schedule.date}}", input["date"], "the schema is not changed")
	assert.True(t, cfg.UsesScheduleTime())
	assert.False(t, (&CronConfig{Input: map[string]any{"a": "b"}}).UsesScheduleTime())
	assert.Nil(t, (&CronConfig{}).InputFor(time.Now()))
}

func TestTriggerConfig_CheckScheduleInput(t *testing.T) {
	tests := map[string]struct {
		trigger *TriggerConfig
		wantErr bool
	}{
		"no trigger":  {trigger: nil},
		"no cron":     {trigger: &TriggerConfig{Type: TriggerWebhook}},
		"known names": {trigger: &TriggerConfig{Cron: &CronConfig{Input: map[string]any{"a": "{{schedule.date}} {{schedule.time}}"}}}},
		"unknown name": {
			trigger: &TriggerConfig{Cron: &CronConfig{Input: map[string]any{"a": []any{"{{schedule.day}}"}}}},
			wantErr: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := tt.trigger.CheckScheduleInput()

			if tt.wantErr {
				require.ErrorIs(t, err, ErrInvalidScheduleInput)
				assert.ErrorContains(t, err, "{{schedule.day}}")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

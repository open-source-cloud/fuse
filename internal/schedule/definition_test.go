package schedule_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

func define(t *testing.T, cfg workflow.CronConfig) *schedule.Definition {
	t.Helper()
	def, err := schedule.NewDefinition("daily", cfg)
	require.NoError(t, err)
	return def
}

func at(value string) time.Time {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func TestDefinition_UsesTheTimezone(t *testing.T) {
	def := define(t, workflow.CronConfig{Expression: "0 6 * * *", Timezone: "America/Sao_Paulo"})

	assert.Equal(t, at("2026-12-24T09:00:00Z"), def.Next(at("2026-12-23T09:00:00Z")))
	assert.Equal(t, "America/Sao_Paulo", def.Location().String())
	assert.False(t, def.IsInterval())
}

func TestDefinition_Invalid(t *testing.T) {
	for name, cfg := range map[string]workflow.CronConfig{
		"expression":              {Expression: "every day"},
		"timezone":                {Expression: "0 6 * * *", Timezone: "Mars"},
		"timezone of an interval": {Expression: "@every 1h", Timezone: "Mars"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := schedule.NewDefinition("daily", cfg)

			assert.Error(t, err)
		})
	}
}

func TestDefinition_Last(t *testing.T) {
	tests := map[string]struct {
		expression       string
		cursor, to, want string
	}{
		"dense, long ago":     {"* * * * *", "2020-01-01T00:00:00Z", "2026-12-24T10:00:30Z", "2026-12-24T10:00:00Z"},
		"sparse":              {"0 0 1 1 *", "2020-06-01T00:00:00Z", "2026-12-24T10:00:00Z", "2026-01-01T00:00:00Z"},
		"the end is included": {"0 * * * *", "2026-12-24T08:00:00Z", "2026-12-24T10:00:00Z", "2026-12-24T10:00:00Z"},
		"the cursor is not":   {"0 * * * *", "2026-12-24T10:00:00Z", "2026-12-24T10:30:00Z", ""},
		"interval":            {"@every 90s", "2026-12-24T10:00:00Z", "2026-12-24T10:05:00Z", "2026-12-24T10:04:30Z"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := define(t, workflow.CronConfig{Expression: tt.expression, Timezone: "UTC"}).Last(at(tt.cursor), at(tt.to))

			if tt.want == "" {
				assert.Zero(t, got)
			} else {
				assert.Equal(t, at(tt.want), got)
			}
		})
	}
}

func TestDefinition_SkipKeepsIntervals(t *testing.T) {
	def := define(t, workflow.CronConfig{Expression: "@every 1h"})
	cursor := at("2026-12-24T10:20:00Z")

	moved := def.Skip(cursor, at("2026-12-24T13:50:00Z"))

	assert.Equal(t, at("2026-12-24T14:20:00Z"), def.Next(moved))
	assert.Equal(t, cursor, def.Skip(cursor, cursor.Add(-time.Hour)))
	assert.Equal(t, cursor, def.Next(def.Before(cursor)))
}

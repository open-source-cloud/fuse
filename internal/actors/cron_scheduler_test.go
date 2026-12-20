package actors

import (
	"testing"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
)

func TestDiffSchedules(t *testing.T) {
	current := map[string]string{"kept": "a", "changed": "b", "removed": "c"}
	desired := map[string]string{"kept": "a", "changed": "b2", "added": "d"}

	add, remove := diffSchedules(current, desired)

	assert.Equal(t, []string{"added", "changed"}, add)
	assert.Equal(t, []string{"changed", "removed"}, remove)
}

func TestCronSignature_ChangesWithConfig(t *testing.T) {
	base := &internalworkflow.CronConfig{Expression: "0 * * * *", Input: map[string]any{"a": 1, "b": 2}}
	sameInputOtherOrder := &internalworkflow.CronConfig{Expression: "0 * * * *", Input: map[string]any{"b": 2, "a": 1}}
	otherTZ := &internalworkflow.CronConfig{Expression: "0 * * * *", Timezone: "America/Sao_Paulo", Input: base.Input}
	otherExpr := &internalworkflow.CronConfig{Expression: "*/5 * * * *", Input: base.Input}

	assert.Equal(t, cronSignature(base), cronSignature(sameInputOtherOrder))
	assert.NotEqual(t, cronSignature(base), cronSignature(otherTZ))
	assert.NotEqual(t, cronSignature(base), cronSignature(otherExpr))
}

func TestCronSpec_AppliesTimezone(t *testing.T) {
	assert.Equal(t, "0 9 * * *", cronSpec(&internalworkflow.CronConfig{Expression: "0 9 * * *"}))
	assert.Equal(t, "CRON_TZ=America/Sao_Paulo 0 9 * * *",
		cronSpec(&internalworkflow.CronConfig{Expression: "0 9 * * *", Timezone: "America/Sao_Paulo"}))
}

package schedule_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// statuses returns the status of the runs of a plan, by the time they stand for.
func statuses(plan *schedule.Plan) map[string]schedule.RunStatus {
	out := make(map[string]schedule.RunStatus, len(plan.Runs))
	for _, run := range plan.Runs {
		out[run.ScheduledFor.Format(time.TimeOnly)] = run.Status
	}
	return out
}

func TestPlanSlots_NothingDue(t *testing.T) {
	def := define(t, workflow.CronConfig{Expression: "0 * * * *"})

	assert.Nil(t, schedule.PlanSlots(def, at("2026-12-24T10:00:00Z"), nil, at("2026-12-24T10:59:59Z")))
}

func TestPlanSlots_Overlap(t *testing.T) {
	open := []*schedule.Run{schedule.NewRun("daily", at("2026-12-24T09:00:00Z"), "", schedule.RunStarted)}
	full := make([]*schedule.Run, 100)
	for i := range full {
		full[i] = schedule.NewRun("daily", at("2026-12-24T09:00:00Z"), "", schedule.RunWaiting)
	}
	tests := map[string]struct {
		overlap  string
		open     []*schedule.Run
		want     schedule.RunStatus
		replaced int
	}{
		"allow is the default": {"", open, schedule.RunStarting, 0},
		"skip while open":      {workflow.OverlapSkip, open, schedule.RunSkipped, 0},
		"skip while free":      {workflow.OverlapSkip, nil, schedule.RunStarting, 0},
		"wait while open":      {workflow.OverlapWait, open, schedule.RunWaiting, 0},
		"wait while free":      {workflow.OverlapWait, nil, schedule.RunStarting, 0},
		"wait with full line":  {workflow.OverlapWait, full, schedule.RunSkipped, 0},
		"cancel while open":    {workflow.OverlapCancel, open, schedule.RunStarting, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			def := define(t, workflow.CronConfig{Expression: "0 * * * *", Overlap: tt.overlap})

			plan := schedule.PlanSlots(def, at("2026-12-24T09:00:00Z"), tt.open, at("2026-12-24T10:00:01Z"))

			require.NotNil(t, plan)
			assert.Equal(t, map[string]schedule.RunStatus{"10:00:00": tt.want}, statuses(plan))
			assert.Len(t, plan.Replaced, tt.replaced)
			assert.Equal(t, at("2026-12-24T10:00:00Z"), plan.To)
			assert.Nil(t, plan.Missed)
			assert.Zero(t, plan.Dropped)
		})
	}
}

func TestPlanSlots_SeveralSlotsAtOnce(t *testing.T) {
	tests := map[string]map[string]schedule.RunStatus{
		workflow.OverlapAllow:  {"10:00:20": schedule.RunStarting, "10:00:40": schedule.RunStarting},
		workflow.OverlapSkip:   {"10:00:20": schedule.RunStarting, "10:00:40": schedule.RunSkipped},
		workflow.OverlapWait:   {"10:00:20": schedule.RunStarting, "10:00:40": schedule.RunWaiting},
		workflow.OverlapCancel: {"10:00:20": schedule.RunSkipped, "10:00:40": schedule.RunStarting},
	}
	for overlap, want := range tests {
		t.Run(overlap, func(t *testing.T) {
			def := define(t, workflow.CronConfig{Expression: "@every 20s", Overlap: overlap})

			plan := schedule.PlanSlots(def, at("2026-12-24T10:00:00Z"), nil, at("2026-12-24T10:00:45Z"))

			assert.Equal(t, want, statuses(plan))
			assert.Equal(t, at("2026-12-24T10:00:40Z"), plan.To)
		})
	}
}

func TestPlanSlots_CatchUp(t *testing.T) {
	// The engine was down from 05:30 on the 20th to 06:30 on the 24th.
	cursor, now := at("2026-12-19T06:00:00Z"), at("2026-12-24T06:30:00Z")
	last := at("2026-12-24T06:00:00Z")
	tests := map[string]struct {
		catchUp  string
		window   time.Duration
		from     string // empty means nothing runs
		wantSlot int
	}{
		"none is the default":  {},
		"none":                 {catchUp: workflow.CatchUpNone},
		"last":                 {catchUp: workflow.CatchUpLast, from: "2026-12-24T06:00:00Z", wantSlot: 1},
		"all":                  {catchUp: workflow.CatchUpAll, from: "2026-12-20T06:00:00Z", wantSlot: 5},
		"all in the window":    {catchUp: workflow.CatchUpAll, window: 48 * time.Hour, from: "2026-12-23T06:00:00Z", wantSlot: 2},
		"last out of a window": {catchUp: workflow.CatchUpLast, window: 10 * time.Minute},
		"all out of a window":  {catchUp: workflow.CatchUpAll, window: 10 * time.Minute},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			def := define(t, workflow.CronConfig{
				Expression: "0 6 * * *", Timezone: "UTC", CatchUp: tt.catchUp, CatchUpWindow: workflow.FlexibleDuration(tt.window),
			})

			plan := schedule.PlanSlots(def, cursor, nil, now)

			require.NotNil(t, plan)
			assert.Equal(t, last, plan.To)
			assert.Empty(t, plan.Runs)
			if tt.from == "" {
				assert.Nil(t, plan.Missed)
				assert.Equal(t, last, plan.Dropped)
				return
			}
			require.NotNil(t, plan.Missed)
			assert.Zero(t, plan.Dropped)
			assert.Equal(t, schedule.OriginCatchUp, plan.Missed.Origin)
			assert.Equal(t, at(tt.from), plan.Missed.From)
			assert.Equal(t, last, plan.Missed.To)
			assert.Equal(t, 1, plan.Missed.Concurrency)
			slots := 0
			for slot := plan.Missed.NextSlot(def, nil); !slot.IsZero(); slot = plan.Missed.NextSlot(def, nil) {
				plan.Missed.Cursor = slot
				slots++
			}
			assert.Equal(t, tt.wantSlot, slots)
		})
	}
}

func TestPlanSlots_MissedAndOnTime(t *testing.T) {
	def := define(t, workflow.CronConfig{Expression: "*/5 * * * *", CatchUp: workflow.CatchUpAll})

	plan := schedule.PlanSlots(def, at("2026-12-24T09:45:00Z"), nil, at("2026-12-24T10:00:30Z"))

	assert.Equal(t, at("2026-12-24T09:50:00Z"), plan.Missed.From)
	assert.Equal(t, at("2026-12-24T09:55:00Z"), plan.Missed.To)
	assert.Equal(t, map[string]schedule.RunStatus{"10:00:00": schedule.RunStarting}, statuses(plan))
}

func TestBackfill_NextSlotSkipsWhatRan(t *testing.T) {
	def := define(t, workflow.CronConfig{Expression: "0 6 * * *", Timezone: "UTC"})
	done := map[time.Time]bool{at("2026-12-20T06:00:00Z"): true, at("2026-12-21T06:00:00Z"): true}
	b := schedule.NewBackfill(def, schedule.OriginRequest, at("2026-12-20T00:00:00Z"), at("2026-12-22T06:00:00Z"), at("2026-12-24T00:00:00Z"))

	assert.Equal(t, at("2026-12-22T06:00:00Z"), b.NextSlot(def, done))
	b.Rerun = true
	assert.Equal(t, at("2026-12-20T06:00:00Z"), b.NextSlot(def, done))
	b.Cursor = b.To
	assert.Zero(t, b.NextSlot(def, done))
}

func TestWorkflowID_IsTheSameOnEveryReplica(t *testing.T) {
	slot := at("2026-12-24T06:00:00Z")
	brt := time.FixedZone("BRT", -3*60*60)

	id := schedule.WorkflowID("daily", slot, "")

	assert.Equal(t, id, schedule.WorkflowID("daily", slot.In(brt), ""))
	assert.NotEqual(t, id, schedule.WorkflowID("daily", slot, "backfill"))
	assert.NotEqual(t, id, schedule.WorkflowID("daily", slot.Add(time.Second), ""))
	assert.NotEqual(t, id, schedule.WorkflowID("other", slot, ""))
}

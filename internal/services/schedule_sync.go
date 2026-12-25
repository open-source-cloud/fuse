package services

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// cronConfig returns the cron trigger of a graph, or nil when it has none.
func cronConfig(graph *workflow.Graph) *workflow.CronConfig {
	trigger := graph.Schema().TriggerConfig
	if trigger == nil || trigger.Type != workflow.TriggerCron {
		return nil
	}
	return trigger.Cron
}

// scheduleDefinition returns the schedule of a graph, or nil when it has no cron trigger.
func scheduleDefinition(schemaID string, graph *workflow.Graph) (*schedule.Definition, error) {
	cfg := cronConfig(graph)
	if cfg == nil {
		return nil, nil
	}
	return schedule.NewDefinition(schemaID, *cfg)
}

// LoadSchedules returns the cron triggers of the saved schemas. skipped names the schemas that are
// turned off, could not be read or have an invalid schedule, with the reason.
func LoadSchedules(graphs GraphService) (defs map[string]*schedule.Definition, skipped map[string]error, err error) {
	items, err := graphs.ListSchemas()
	if err != nil {
		return nil, nil, err
	}
	defs, skipped = make(map[string]*schedule.Definition), make(map[string]error)
	for _, item := range items {
		graph, err := graphs.FindByID(item.SchemaID)
		if err != nil {
			skipped[item.SchemaID] = err
			continue
		}
		def, err := scheduleDefinition(item.SchemaID, graph)
		if def == nil && err == nil {
			continue
		}
		if err == nil && graph.Disabled() != nil {
			err = ErrSchemaDisabled
		}
		if err != nil {
			skipped[item.SchemaID] = err
			continue
		}
		defs[item.SchemaID] = def
	}
	return defs, skipped, nil
}

// SyncSchedule returns the stored state of a schedule. A new schedule and one whose expression or
// timezone changed start from now. state is what was read before, or nil.
func SyncSchedule(repo repositories.ScheduleRepository, def *schedule.Definition, state *schedule.State, now time.Time) (*schedule.State, error) {
	cfg := def.Config
	if state != nil && state.Expression == cfg.Expression && state.Timezone == cfg.Timezone {
		return state, nil
	}
	want := &schedule.State{
		SchemaID: def.SchemaID, Expression: cfg.Expression, Timezone: cfg.Timezone, Cursor: now.UTC().Truncate(time.Second),
	}
	if state == nil {
		created, err := repo.Create(want)
		if err != nil {
			return nil, err
		}
		if created {
			return want, nil
		}
		return repo.Get(def.SchemaID)
	}
	if _, err := repo.Redefine(state, want); err != nil {
		return nil, err
	}
	return repo.Get(def.SchemaID)
}

// findSchedule is Get with nil for a schedule that was not stored yet.
func findSchedule(repo repositories.ScheduleRepository, schemaID string) (*schedule.State, error) {
	state, err := repo.Get(schemaID)
	if errors.Is(err, repositories.ErrScheduleNotFound) {
		return nil, nil
	}
	return state, err
}

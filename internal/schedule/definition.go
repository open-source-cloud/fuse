package schedule

import (
	"fmt"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

// Definition is the cron trigger of a schema, ready to compute slots.
type Definition struct {
	SchemaID string
	Config   workflow.CronConfig
	schedule cron.Schedule
	location *time.Location
}

// NewDefinition parses the cron trigger of a schema.
func NewDefinition(schemaID string, cfg workflow.CronConfig) (*Definition, error) {
	parsed, err := cron.ParseStandard(cfg.Spec())
	if err != nil {
		return nil, fmt.Errorf("cron expression %q: %w", cfg.Expression, err)
	}
	d := &Definition{SchemaID: schemaID, Config: cfg, schedule: parsed, location: time.Local}
	if spec, ok := parsed.(*cron.SpecSchedule); ok {
		d.location = spec.Location
	} else if cfg.Timezone != "" {
		if d.location, err = time.LoadLocation(cfg.Timezone); err != nil {
			return nil, fmt.Errorf("timezone %q: %w", cfg.Timezone, err)
		}
	}
	return d, nil
}

// Location is the timezone the expression is read in.
func (d *Definition) Location() *time.Location { return d.location }

// Next returns the first slot after t, or the zero time when there is none.
func (d *Definition) Next(t time.Time) time.Time {
	next := d.schedule.Next(t.In(d.location))
	if next.IsZero() {
		return next
	}
	return next.UTC()
}

// Skip returns the latest cursor that is not after to and keeps the slots after to unchanged. An
// "@every" schedule counts from its cursor, so it moves by whole intervals.
func (d *Definition) Skip(cursor, to time.Time) time.Time {
	if !to.After(cursor) {
		return cursor
	}
	if every, ok := d.schedule.(cron.ConstantDelaySchedule); ok {
		return cursor.Add(to.Sub(cursor) / every.Delay * every.Delay)
	}
	return to.UTC().Truncate(time.Second)
}

// Before returns the cursor whose next slot is the first one at or after t.
func (d *Definition) Before(t time.Time) time.Time {
	if every, ok := d.schedule.(cron.ConstantDelaySchedule); ok {
		return t.Add(-every.Delay)
	}
	return t.Add(-time.Nanosecond).UTC().Truncate(time.Second)
}

// Last returns the latest slot after the cursor and not after to, or the zero time.
func (d *Definition) Last(cursor, to time.Time) time.Time {
	var last time.Time
	for step := time.Minute; ; step *= 2 {
		from := d.Skip(cursor, to.Add(-step))
		for next := d.Next(from); !next.IsZero() && !next.After(to); next = d.Next(next) {
			last = next
		}
		if !last.IsZero() || !from.After(cursor) {
			return last
		}
	}
}

// IsInterval reports whether the schedule is an "@every" one, which has no fixed times.
func (d *Definition) IsInterval() bool {
	_, ok := d.schedule.(cron.ConstantDelaySchedule)
	return ok
}

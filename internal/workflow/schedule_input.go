package workflow

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

// ErrInvalidScheduleInput is returned when the input of a cron trigger has an unknown placeholder.
var ErrInvalidScheduleInput = errors.New("invalid schedule input")

// schedulePlaceholder finds {{schedule.NAME}} in the input of a cron trigger.
var schedulePlaceholder = regexp.MustCompile(`\{\{\s*schedule\.([^{}\s]*)\s*\}\}`)

// scheduleFields are the names a placeholder can use, with how the time of the run is written.
var scheduleFields = map[string]string{
	"date": time.DateOnly,
	"time": time.RFC3339,
}

// CheckScheduleInput returns an error when the input of a cron trigger has a placeholder that does
// not exist. A run would otherwise receive the text as it is.
func (t *TriggerConfig) CheckScheduleInput() error {
	if t == nil || t.Cron == nil {
		return nil
	}
	var err error
	mapStrings(t.Cron.Input, func(s string) string {
		for _, match := range schedulePlaceholder.FindAllStringSubmatch(s, -1) {
			if _, known := scheduleFields[match[1]]; !known && err == nil {
				err = fmt.Errorf("%w: %s does not exist, use {{schedule.date}} or {{schedule.time}}", ErrInvalidScheduleInput, match[0])
			}
		}
		return s
	})
	return err
}

// UsesScheduleTime reports whether the input tells a run which time it stands for.
func (c *CronConfig) UsesScheduleTime() bool {
	used := false
	mapStrings(c.Input, func(s string) string {
		used = used || schedulePlaceholder.MatchString(s)
		return s
	})
	return used
}

// InputFor returns the input of the run that stands for slot. The location of slot is the one dates
// are written in.
func (c *CronConfig) InputFor(slot time.Time) map[string]any {
	if c.Input == nil {
		return nil
	}
	out, _ := mapStrings(c.Input, func(s string) string {
		return schedulePlaceholder.ReplaceAllStringFunc(s, func(match string) string {
			layout, known := scheduleFields[schedulePlaceholder.FindStringSubmatch(match)[1]]
			if !known {
				return match
			}
			return slot.Format(layout)
		})
	}).(map[string]any)
	return out
}

// mapStrings returns a copy of a JSON value with fn applied to every string in it, but not to keys.
func mapStrings(value any, fn func(string) string) any {
	switch v := value.(type) {
	case string:
		return fn(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = mapStrings(item, fn)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = mapStrings(item, fn)
		}
		return out
	default:
		return value
	}
}

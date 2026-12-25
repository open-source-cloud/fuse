package workflow

import (
	"errors"
	"fmt"
	"time"
)

// ErrInvalidQueueing is returned when the debounce or the priority of a schema cannot work.
var ErrInvalidQueueing = errors.New("invalid queueing settings")

// Bounds of a debounce.
const (
	minDebounceWait    = time.Second
	maxDebounceWait    = 24 * time.Hour
	maxDebounceMaxWait = 7 * 24 * time.Hour
	// defaultMaxWaitFactor gives MaxWait, as a multiple of Wait, when the schema has none.
	defaultMaxWaitFactor = 10
)

// DebounceConfig joins events that repeat into one execution (ADR-0094). An execution waits until no
// other event with the same key arrives for Wait, and only the one of the latest event runs.
type DebounceConfig struct {
	// Key is an expression over the trigger input that says which events are the same (e.g.
	// "input.orderId"). Without it, all events of the schema are.
	Key string `json:"key,omitempty"`
	// Wait is how long nothing may arrive before the execution starts (1s to 24h).
	Wait FlexibleDuration `json:"wait" swaggertype:"string" example:"30s"`
	// MaxWait is the longest the first event waits when others keep arriving (at most 168h). Without
	// it, ten times Wait.
	MaxWait FlexibleDuration `json:"maxWait,omitempty" swaggertype:"string" example:"5m"`
}

// Limit returns the longest the first event waits.
func (d *DebounceConfig) Limit() time.Duration {
	if d.MaxWait > 0 {
		return d.MaxWait.Duration()
	}
	return min(d.Wait.Duration()*defaultMaxWaitFactor, maxDebounceMaxWait)
}

// CheckDebounce refuses a debounce with values out of range, a key that is not an expression, or on a
// workflow where each execution has to run: one that answers its caller, or one on a schedule.
func (f *GraphSchema) CheckDebounce() error {
	d := f.Debounce
	if d == nil {
		return nil
	}
	wait, limit := d.Wait.Duration(), d.MaxWait.Duration()
	if wait < minDebounceWait || wait > maxDebounceWait {
		return fmt.Errorf("%w: debounce.wait must be between %s and %s", ErrInvalidQueueing, minDebounceWait, maxDebounceWait)
	}
	if limit != 0 && (limit < wait || limit > maxDebounceMaxWait) {
		return fmt.Errorf("%w: debounce.maxWait must be between debounce.wait and %s", ErrInvalidQueueing, maxDebounceMaxWait)
	}
	if err := checkQueueExpression(d.Key); err != nil {
		return fmt.Errorf("%w: debounce.key: %w", ErrInvalidQueueing, err)
	}
	if user := f.needsEveryExecution(); user != "" {
		return fmt.Errorf("%w: debounce does not work with %s, where every execution has to run", ErrInvalidQueueing, user)
	}
	return nil
}

func (f *GraphSchema) needsEveryExecution() string {
	trigger := f.TriggerConfig
	switch {
	case f.Chat != nil && f.Chat.Enabled:
		return "chat"
	case f.A2A != nil && f.A2A.Enabled:
		return "a2a"
	case trigger != nil && trigger.Type == TriggerCron:
		return "a cron trigger"
	case trigger != nil && trigger.Webhook != nil && trigger.Webhook.Reply != nil:
		return "a webhook that replies with the result"
	default:
		return ""
	}
}

// CheckPriority refuses a priority that is not an expression.
func (f *GraphSchema) CheckPriority() error {
	if f.Concurrency == nil {
		return nil
	}
	if err := checkQueueExpression(f.Concurrency.Priority); err != nil {
		return fmt.Errorf("%w: concurrency.priority: %w", ErrInvalidQueueing, err)
	}
	return nil
}

package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/condition"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AwakeableStatus represents the status of an awakeable
type AwakeableStatus string

const (
	// AwakeablePending the awakeable is waiting to be resolved
	AwakeablePending AwakeableStatus = "pending"
	// AwakeableResolved the awakeable has been resolved by an external system
	AwakeableResolved AwakeableStatus = "resolved"
	// AwakeableTimedOut the awakeable timed out before being resolved
	AwakeableTimedOut AwakeableStatus = "timed_out"
	// AwakeableCancelled the awakeable was cancelled (e.g., workflow cancelled)
	AwakeableCancelled AwakeableStatus = "cancelled"
)

// Awakeable represents a durable promise that can be resolved externally
type Awakeable struct {
	ID         string          `json:"id"`
	WorkflowID workflow.ID     `json:"workflowId"`
	ExecID     workflow.ExecID `json:"execId"`
	ThreadID   uint16          `json:"threadId"`
	CreatedAt  time.Time       `json:"createdAt"`
	Timeout    time.Duration   `json:"timeout"`
	DeadlineAt time.Time       `json:"deadlineAt"`
	Status     AwakeableStatus `json:"status"`
	Result     map[string]any  `json:"result,omitempty"`
	// Key is a name that the answer brings, such as an order or a phone number, so that whoever has the
	// answer needs no ID. It counts only inside Environment. Empty when the wait has none.
	Key         string `json:"key,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Filter is an expression over data, the answer. Only an answer for which it is true ends the wait.
	Filter string `json:"filter,omitempty"`
}

// maxWaitKey is the longest key of a wait, in characters.
const maxWaitKey = 255

// ErrNotTheAnswer is returned when the filter of a wait refuses an answer.
var ErrNotTheAnswer = errors.New("the filter of the wait does not accept this data")

// WaitKey returns the key of a wait as text. A number is written without an exponent, so a phone number
// is the same key as a number and as text.
func WaitKey(value any) (string, error) {
	var key string
	switch value := value.(type) {
	case string:
		key = strings.TrimSpace(value)
	case float64:
		key = strconv.FormatFloat(value, 'f', -1, 64)
	case int, int64, json.Number:
		key = fmt.Sprint(value)
	case nil:
	default:
		return "", fmt.Errorf("the key must be text or a number, not %T", value)
	}
	if key == "" {
		return "", errors.New("the key is empty")
	}
	if utf8.RuneCountInString(key) > maxWaitKey {
		return "", fmt.Errorf("the key is longer than %d characters", maxWaitKey)
	}
	return key, nil
}

// CheckWaitFilter refuses a filter that cannot be read.
func CheckWaitFilter(filter string) error {
	if filter == "" {
		return nil
	}
	if err := condition.CheckBool(filter, map[string]any{"data": map[string]any{}}); err != nil {
		return fmt.Errorf("the filter is not valid, it is an expression over data that is true or false: %w", err)
	}
	return nil
}

// Accepts returns ErrNotTheAnswer when the wait is for something else than data. A filter that fails, as
// on a field that is not there, does not accept it either.
func (a *Awakeable) Accepts(data map[string]any) error {
	if a.Filter == "" {
		return nil
	}
	ok, err := condition.EvalBool(a.Filter, map[string]any{"data": data})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotTheAnswer, err)
	}
	if !ok {
		return ErrNotTheAnswer
	}
	return nil
}

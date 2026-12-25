package data

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// timeout is how long one node may run.
	timeout = 30 * time.Second
	// checkEvery is how many steps pass between two looks at the clock.
	checkEvery = 256
	// maxReportedErrors caps the errors output of onError skip.
	maxReportedErrors = 100

	onErrorFail = "fail"
	onErrorSkip = "skip"
)

var (
	// ErrInput is wrapped by every error about a missing or malformed input
	ErrInput = errors.New("invalid input")
	// ErrTimeout is returned when a node runs for longer than timeout
	ErrTimeout = fmt.Errorf("stopped after %s: use fewer items or a simpler expression", timeout)
	// ErrLargeTimeout is ErrTimeout for a node that works on a file of rows
	ErrLargeTimeout = fmt.Errorf("stopped after %s", largeTimeout)
)

// run is one execution of a data function: its input, its deadline and its size budget.
type run struct {
	ctx    context.Context
	input  *workflow.FunctionInput
	budget budget
	steps  int
	// The rest is for files of rows, see large.go.
	files *files.Store
	large bool
	// state is what a function may remember between the rows of a file.
	state budget
	// outputKey is where the items go when the node writes a file.
	outputKey string
}

// handler adapts fn to a workflow function that runs within the time limit.
func handler(fn func(*run) (map[string]any, error)) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		output, err := fn(newRun(ctx, execInfo.Input))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(output), nil
	}
}

func newRun(ctx context.Context, input *workflow.FunctionInput) *run {
	return &run{ctx: ctx, input: input, budget: newBudget()}
}

// step counts one unit of work and fails once the deadline has passed.
func (r *run) step() error {
	r.steps++
	if r.steps%checkEvery == 0 && r.ctx.Err() != nil {
		return r.timeoutError()
	}
	return nil
}

func (r *run) timeoutError() error {
	if r.large {
		return ErrLargeTimeout
	}
	return ErrTimeout
}

// value returns an input as plain JSON data. It has its own budget, so a large input does not
// take from what the output may hold.
func (r *run) value(name string) (any, error) {
	b := newBudget()
	v, err := b.clean(r.input.Get(name))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

// list returns a required list input.
func (r *run) list(name string) ([]any, error) {
	v, err := r.value(name)
	if err != nil {
		return nil, err
	}
	switch l := v.(type) {
	case []any:
		return l, nil
	case nil:
		return nil, fmt.Errorf("%w: %s is required and must be a list", ErrInput, name)
	}
	return nil, fmt.Errorf("%w: %s must be a list, got %s", ErrInput, name, typeName(v))
}

// objects returns a required list input whose items must all be objects.
func (r *run) objects(name string) ([]map[string]any, error) {
	l, err := r.list(name)
	if err != nil {
		return nil, err
	}
	return asObjects(name, l)
}

func asObjects(name string, l []any) ([]map[string]any, error) {
	out := make([]map[string]any, len(l))
	for i, v := range l {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: %s[%d] must be an object, got %s", ErrInput, name, i, typeName(v))
		}
		out[i] = m
	}
	return out, nil
}

// object returns an optional object input, nil when it is not set.
func (r *run) object(name string) (map[string]any, error) {
	v, err := r.value(name)
	if err != nil || v == nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s must be an object, got %s", ErrInput, name, typeName(v))
	}
	return m, nil
}

// names returns an optional list of names. One name may be given as plain text.
func (r *run) names(name string) ([]string, error) {
	v, err := r.value(name)
	if err != nil {
		return nil, err
	}
	switch l := v.(type) {
	case nil:
		return nil, nil
	case string:
		if l == "" {
			return nil, nil
		}
		return []string{l}, nil
	case []any:
		out := make([]string, len(l))
		for i, item := range l {
			s, ok := item.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("%w: %s[%d] must be a field name", ErrInput, name, i)
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: %s must be a list of field names", ErrInput, name)
}

func (r *run) text(name string) (string, error) {
	switch v := r.input.Get(name).(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("%w: %s must be text", ErrInput, name)
	}
}

func (r *run) textOr(name, def string) (string, error) {
	s, err := r.text(name)
	if s == "" {
		s = def
	}
	return s, err
}

// asWhole reads a whole number. Numbers written in a workflow arrive as float64.
func asWhole(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		return int(n), n == math.Trunc(n) && math.Abs(n) < 1<<53
	}
	return 0, false
}

// whole returns an optional whole number that is at least lowest.
func (r *run) whole(name string, def, lowest int) (int, error) {
	v, err := r.value(name)
	if err != nil || v == nil {
		return def, err
	}
	n, ok := asWhole(v)
	if !ok || n < lowest {
		return 0, fmt.Errorf("%w: %s must be a whole number of at least %d", ErrInput, name, lowest)
	}
	return n, nil
}

// choice returns a text input that must be one of options. The first option is the default.
func (r *run) choice(name string, options ...string) (string, error) {
	s, err := r.text(name)
	if err != nil {
		return "", err
	}
	if s == "" {
		return options[0], nil
	}
	for _, o := range options {
		if s == o {
			return s, nil
		}
	}
	return "", fmt.Errorf("%w: %s must be one of %v, got %q", ErrInput, name, options, s)
}

func (r *run) flag(name string, def bool) (bool, error) {
	switch v := r.input.Get(name).(type) {
	case nil:
		return def, nil
	case bool:
		return v, nil
	case string:
		if v == "" {
			return def, nil
		}
		if b, err := strconv.ParseBool(v); err == nil {
			return b, nil
		}
	}
	return false, fmt.Errorf("%w: %s must be true or false", ErrInput, name)
}

// itemErrors applies the onError input to items that fail.
type itemErrors struct {
	skip  bool
	list  []any
	count int
}

func (r *run) itemErrors() (*itemErrors, error) {
	mode, err := r.choice("onError", onErrorFail, onErrorSkip)
	if err != nil {
		return nil, err
	}
	return &itemErrors{skip: mode == onErrorSkip, list: []any{}}, nil
}

// add records the failure of one item. It returns the error that must stop the node, if any:
// limits always stop it, since skipping items would not help.
func (e *itemErrors) add(index int, err error) error {
	if !e.skip || isLimit(err) {
		return fmt.Errorf("item %d: %w", index, err)
	}
	e.count++
	if len(e.list) < maxReportedErrors {
		e.list = append(e.list, map[string]any{"index": index, "error": err.Error()})
	}
	return nil
}

// output adds the errors to the output of a node.
func (e *itemErrors) output(out map[string]any) map[string]any {
	out["errors"], out["errorCount"] = e.list, e.count
	return out
}

func isLimit(err error) bool {
	return errors.Is(err, ErrTimeout) || errors.Is(err, ErrLargeTimeout) || errors.Is(err, ErrTooLarge)
}

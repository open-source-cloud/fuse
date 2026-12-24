package workflow

import (
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ErrInputType is returned for a node input whose value does not fit the type the function declares.
var ErrInputType = errors.New("wrong input type")

// journalInputError is the JournalEntry.Data field that keeps an input error with the step it stops,
// so a resumed workflow does not run the step without the value.
const journalInputError = "inputError"

// inputTypeError is an ErrInputType that knows its input.
type inputTypeError struct {
	param string
	error
}

func (e *inputTypeError) Unwrap() error { return e.error }

// newInputTypeError names the types and never the value, which can be private.
func newInputTypeError(nodeID, param, expected string, value any) error {
	return &inputTypeError{
		param: param,
		error: fmt.Errorf("%w: node %q: input %q expects %s, got %T", ErrInputType, nodeID, param, expected, value),
	}
}

// withoutInputs drops from err the errors about inputs that were given another value.
func withoutInputs(err error, replaced map[string]any) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		all := joined.Unwrap()
		left := make([]error, 0, len(all))
		for _, e := range all {
			left = append(left, withoutInputs(e, replaced))
		}
		return errors.Join(left...)
	}
	var typeErr *inputTypeError
	if errors.As(err, &typeErr) {
		if _, ok := replaced[typeErr.param]; ok {
			return nil
		}
	}
	return err
}

func journalDataFor(inputErr error) map[string]any {
	if inputErr == nil {
		return nil
	}
	return map[string]any{journalInputError: inputErr.Error()}
}

func (w *Workflow) setInputError(execID workflow.ExecID, message string) {
	if message == "" {
		return
	}
	if w.inputErrors == nil {
		w.inputErrors = map[string]string{}
	}
	w.inputErrors[execID.String()] = message
}

// InputError returns why a step cannot run with the input it was given, empty when it can.
func (w *Workflow) InputError(execID workflow.ExecID) string {
	return w.inputErrors[execID.String()]
}

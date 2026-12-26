package data

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Large sets of rows go in and out as files (ADR-0090), one row at a time. What a function must
// remember between rows, such as its groups, counts against run.state.

// largeTimeout is how long a node that reads or writes a file of rows may run.
const largeTimeout = 2 * time.Hour

var (
	// ErrStateTooLarge is returned when a function would have to remember too much of a file
	ErrStateTooLarge = errors.New("too much to hold in memory")
	// errStop ends the reading of a source early, without a failure
	errStop = errors.New("stop")
)

// large adapts fn like handler does. With a file of rows, in or out, it works outside the workflow's
// worker, since that takes minutes. fileInputs name the inputs that hold a file of rows.
func large(store *files.Store, fn func(*run) (map[string]any, error), fileInputs ...string) workflow.Function {
	small := handler(fn)
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		toFile, err := rowfile.Wanted(execInfo.Input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		isLarge := toFile
		for _, name := range fileInputs {
			isLarge = isLarge || execInfo.Input.Get(name) != nil
		}
		if !isLarge {
			return small(execInfo)
		}
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeout(execInfo.Context(), largeTimeout)
			defer cancel()
			r := newRun(ctx, execInfo.Input)
			r.files, r.large, r.state = store, true, newBudget()
			if toFile {
				r.outputKey = rowfile.Key(execInfo, execInfo.Input.GetStr("file"))
			}
			output, err := guarded(r, fn)
			if err != nil {
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
				return
			}
			execInfo.Finish(workflow.NewFunctionSuccessOutput(output))
		})
		return workflow.NewFunctionResultAsync(), nil
	}
}

// guarded turns a panic into an error: in a goroutine it would stop the engine.
func guarded(r *run, fn func(*run) (map[string]any, error)) (output map[string]any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("the node failed: %v", p)
		}
	}()
	return fn(r)
}

// hold counts what stays in memory while a file is read. A list given as values is already bounded.
func (r *run) hold(values, text int) error {
	if !r.large {
		return nil
	}
	if r.state.spend(values, text) != nil {
		return fmt.Errorf("%w: at most %d values and %d MiB of text", ErrStateTooLarge, maxValues, maxText>>20)
	}
	return nil
}

// source is a list of items: values, or the rows of files. It can be read more than once.
type source struct {
	run   *run
	name  string
	items []any
	refs  []rowfile.Ref
}

// source reads the list in the input name, or the file of rows in the input fileName.
func (r *run) source(name, fileName string) (*source, error) {
	given := r.input.Get(fileName)
	if given == nil {
		if r.input.Get(name) == nil {
			return nil, fmt.Errorf("%w: %s is required, or %s", ErrInput, name, fileName)
		}
		items, err := r.list(name)
		return &source{run: r, name: name, items: items}, err
	}
	if r.input.Get(name) != nil {
		return nil, fmt.Errorf("%w: set %s or %s, not both", ErrInput, name, fileName)
	}
	ref, err := rowfile.ParseRef(given)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	return &source{run: r, name: name, refs: []rowfile.Ref{ref}}, nil
}

func (r *run) itemsSource() (*source, error) { return r.source("items", "rowsFile") }

// each calls fn with every item, until fn fails or returns errStop.
func (s *source) each(fn func(i int, item any) error) error {
	err := s.read(fn)
	if errors.Is(err, errStop) {
		return nil
	}
	return err
}

func (s *source) read(fn func(i int, item any) error) error {
	for i, item := range s.items {
		if err := s.run.step(); err != nil {
			return err
		}
		if err := fn(i, item); err != nil {
			return err
		}
	}
	index := 0
	for _, ref := range s.refs {
		if s.run.files == nil {
			return fmt.Errorf("%w: files of rows are not available here", ErrInput)
		}
		err := rowfile.Read(s.run.ctx, s.run.files, ref, 0, func(_ int, row map[string]any) error {
			if err := s.run.step(); err != nil {
				return err
			}
			s.run.budget = newBudget()
			item, err := s.run.budget.clean(row)
			if err != nil {
				return fmt.Errorf("item %d: %w", index, err)
			}
			index++
			return fn(index-1, item)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// eachObject is each for functions that need objects.
func (s *source) eachObject(fn func(i int, item map[string]any) error) error {
	return s.each(func(i int, item any) error {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: %s[%d] must be an object, got %s", ErrInput, s.name, i, typeName(item))
		}
		return fn(i, m)
	})
}

// count is the number of items. A file says it in its reference.
func (s *source) count() int {
	n := len(s.items)
	for _, ref := range s.refs {
		n += ref.Count
	}
	return n
}

// emit returns the items that produce passes to add: as values in items, or as a file in rowsFile.
func (r *run) emit(produce func(add func(any) error) error) (map[string]any, error) {
	if r.outputKey != "" {
		return r.emitFile(produce)
	}
	out := []any{}
	held := newBudget()
	err := produce(func(item any) error {
		if r.large {
			r.budget = newBudget()
			cost := sizeOf(item)
			if err := held.spend(cost.values, cost.text); err != nil {
				return fmt.Errorf("%w: set output to file", err)
			}
		}
		out = append(out, item)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": out, "count": len(out)}, nil
}

func (r *run) emitFile(produce func(add func(any) error) error) (map[string]any, error) {
	if r.files == nil {
		return nil, fmt.Errorf("%w: files of rows are not available here", ErrInput)
	}
	ref, err := rowfile.Write(r.ctx, r.files, r.outputKey, "", func(add func(any) error) error {
		return produce(func(item any) error {
			if _, ok := item.(map[string]any); !ok {
				return fmt.Errorf("%w: a file of rows holds objects, got %s", ErrInput, typeName(item))
			}
			r.budget = newBudget()
			return add(item)
		})
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"rowsFile": ref.Output(), "count": ref.Count}, nil
}

var (
	largeInput = []workflow.ParameterSchema{
		param("rowsFile", typeObject, "Instead of items: the rowsFile output of an earlier node, for sets of rows too large to pass as values", nil),
	}
	largeOutput = []workflow.ParameterSchema{
		param("output", typeString, "values (default) returns items. file writes them to a file and returns rowsFile", "values").OneOf("values", "file"),
		param("file", typeString, "With output file: key to keep the file under. Default: a temporary file, deleted with the execution", nil),
	}
	rowsFileOutput = param("rowsFile", typeObject, "With output file: the reference to the rows, for the next node", nil)
	listParam      = param("items", typeList, "The list to work on. Required without rowsFile", nil)
)

// largeMetadata adds the inputs and the output of files of rows to a function that works on items.
func largeMetadata(input, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	in := append([]workflow.ParameterSchema{listParam}, largeInput...)
	in = append(append(in, input...), largeOutput...)
	return metadata(in, append([]workflow.ParameterSchema{itemsOutput, countOutput, rowsFileOutput}, output...))
}

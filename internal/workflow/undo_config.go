package workflow

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
)

// ErrInvalidUndo is wrapped by every error that says why a schema cannot undo a step the way it asks.
var ErrInvalidUndo = errors.New("invalid undo")

// defaultUndoTimeout ends the undo of a step that gives no result, so an execution always ends.
const defaultUndoTimeout = 5 * time.Minute

// UndoConfig says how to undo what a step did (ADR-0095). It runs when the execution fails, reaches
// its timeout or is cancelled after the step ended.
type UndoConfig struct {
	// Function is the function that undoes the step
	Function string `json:"function" yaml:"function" validate:"required"`
	// Input maps the input of the function. It can read the output of the step and of the steps before it.
	Input []InputMapping `json:"input,omitempty" yaml:"input,omitempty"`
	// Retry says how often to try again. By default 3 times, with a growing pause.
	Retry *RetryPolicy `json:"retry,omitempty" yaml:"retry,omitempty"`
	// Timeout limits one try. By default 5 minutes. A sub-workflow has no limit unless it is set.
	Timeout *TimeoutConfig `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	// EvenIfFailed also undoes the step when it failed or when nobody knows how it ended
	EvenIfFailed bool `json:"evenIfFailed,omitempty" yaml:"evenIfFailed,omitempty"`
}

func (u *UndoConfig) clone() *UndoConfig {
	if u == nil {
		return nil
	}
	clone := *u
	clone.Input = make([]InputMapping, len(u.Input))
	for i, mapping := range u.Input {
		clone.Input[i] = mapping.Clone()
	}
	if u.Retry != nil {
		retry := *u.Retry
		clone.Retry = &retry
	}
	if u.Timeout != nil {
		timeout := *u.Timeout
		clone.Timeout = &timeout
	}
	return &clone
}

func (u *UndoConfig) retryPolicy() RetryPolicy {
	if u.Retry != nil {
		return *u.Retry
	}
	return DefaultRetryPolicy()
}

func (u *UndoConfig) timeout() time.Duration {
	if u.Timeout != nil && u.Timeout.Execution > 0 {
		return u.Timeout.Execution.Duration()
	}
	if u.Function == system.SubWorkflowFullFunctionID {
		return 0
	}
	return defaultUndoTimeout
}

var (
	// stepsWithoutUndo only move the execution along, so there is nothing to undo.
	stepsWithoutUndo = []string{system.SleepFullFunctionID, system.WaitFullFunctionID, system.ForEachFullFunctionID}
	// notUndoFunctions need the execution to go on after them, or a person to answer.
	notUndoFunctions = append([]string{system.RespondFullFunctionID, system.ResumeFullFunctionID, approvalFunctionID, agentFunctionID}, stepsWithoutUndo...)
)

// CheckUndo refuses an undo that could not run.
func (f *GraphSchema) CheckUndo() error {
	for _, node := range f.Nodes {
		if node == nil || node.Undo == nil {
			continue
		}
		if _, err := node.checkUndo(); err != nil {
			return fmt.Errorf("%w (node %s)", err, node.ID)
		}
	}
	return nil
}

// checkUndo returns what is wrong with the undo of the node, and the field that is.
func (n *NodeSchema) checkUndo() (field string, err error) {
	if slices.Contains(stepsWithoutUndo, n.Function) {
		return "", fmt.Errorf("%w: %s does nothing that can be undone; put undo on the steps that do", ErrInvalidUndo, n.Function)
	}
	if slices.Contains(notUndoFunctions, n.Undo.Function) {
		return ".function", fmt.Errorf("%w: %s cannot undo a step", ErrInvalidUndo, n.Undo.Function)
	}
	for i, mapping := range n.Undo.Input {
		field := fmt.Sprintf(".input[%d]", i)
		if err := checkStaticMapping(n.Undo.Function, mapping); err != nil {
			return field, err
		}
		if n.Undo.Function == system.SubWorkflowFullFunctionID && mapping.MapTo == "async" && mapping.Value != false {
			return field, fmt.Errorf("%w: the execution waits for a sub-workflow that undoes a step, so it cannot be async", ErrInvalidUndo)
		}
	}
	return "", nil
}

func (f *GraphSchema) hasUndo() bool {
	return slices.ContainsFunc(f.Nodes, func(n *NodeSchema) bool { return n != nil && n.Undo != nil })
}

// undoStep is what a node needs to run its undo: a node for the function, and the edge to it that
// carries the input.
type undoStep struct {
	config *UndoConfig
	node   *Node
}

func newUndoStep(schema *NodeSchema) *undoStep {
	if schema.Undo == nil {
		return nil
	}
	return &undoStep{
		config: schema.Undo,
		node:   newNode(&NodeSchema{ID: schema.ID, Function: schema.Undo.Function}),
	}
}

func (u *undoStep) edgeFrom(node *Node) *Edge {
	id := "undo of " + node.ID()
	return newEdge(id, node, u.node, &EdgeSchema{ID: id, From: node.ID(), To: node.ID(), Input: u.config.Input})
}

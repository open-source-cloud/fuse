package workflow

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var errTooManyIterations = errors.New("too many iterations of the loop run at the same time")

// StartForEachIteration creates a new dynamic execution thread for a single
// ForEach iteration and returns the RunFunctionAction that dispatches the first
// node in the loop body.
//
// loopExecID is the execution of the foreach step and index the place of the iteration in it, from 0.
// It finds the "each" output edge from the foreach node (identified by nodeID),
// allocates a new thread ID that does not collide with any existing thread, and
// wires up the audit log / journal entries required for tracing.
//
// The input of the first loop node is the iteration values (item or batch, index, total,
// isLast) plus the "each" edge's own input mappings. A flow mapping whose variable starts with
// the foreach node id ("loop.item") reads from this iteration; other mappings resolve as on any
// edge.
//
// The returned threadID must be passed to ForEachState.StartBatch so the
// WorkflowHandler can correlate the result message back to the iteration.
//
// The whole body runs on the iteration's own thread, and its nodes read the outputs of their own
// iteration ("loop.item" included).
//
// One path is followed at a time: conditions and onError edges are fine, and a step that starts two
// branches fails the workflow. EndForEachIteration has to be called when the iteration ends.
func (w *Workflow) StartForEachIteration(loopExecID workflow.ExecID, index int, nodeID string, iterInput map[string]any) (*workflowactions.RunFunctionAction, uint16, error) {
	forEachNode, err := w.graph.FindNode(nodeID)
	if err != nil {
		return nil, 0, fmt.Errorf("foreach node %q not found: %w", nodeID, err)
	}

	eachEdge := findNamedOutputEdge(forEachNode, "each")
	if eachEdge == nil {
		return nil, 0, fmt.Errorf("foreach node %q has no output edge named \"each\"", nodeID)
	}

	dynamicThreadID, ok := w.threads.AllocateDynamicID(w.graph.lastThread)
	if !ok {
		return nil, 0, errTooManyIterations
	}
	iterNode := eachEdge.To()
	args, inputErr := w.forEachIterationArgs(nodeID, eachEdge, iterInput)

	// Use the dynamic thread ID in the ExecID so that async result messages can
	// be routed back to the correct thread.
	execID := workflow.NewExecID(dynamicThreadID)

	newThread := w.threads.New(dynamicThreadID, execID)
	newThread.iterationOutputs = map[string]any{nodeID: iterInput}

	w.journal.Append(JournalEntry{
		Type:     JournalForEachIterationStarted,
		ThreadID: newThread.ID(),
		ExecID:   execID.String(),
		Data:     w.iterationData(loopExecID, index, nodeID, iterInput),
	})
	w.stepKeys.startIteration(newThread.ID(), loopExecID.String(), index)
	w.stepKeys.startStep(newThread.ID(), iterNode.ID(), execID.String())
	w.auditLog.NewEntry(newThread.ID(), iterNode.ID(), execID.String(), args)
	w.journal.Append(JournalEntry{
		Type:           JournalStepStarted,
		ThreadID:       newThread.ID(),
		FunctionNodeID: iterNode.ID(),
		ExecID:         execID.String(),
		Input:          args,
		Data:           journalDataFor(inputErr),
	})
	if inputErr != nil {
		w.setInputError(execID, inputErr.Error())
	}

	return &workflowactions.RunFunctionAction{
		ThreadID:       newThread.ID(),
		FunctionID:     iterNode.FunctionID(),
		FunctionExecID: execID,
		Args:           args,
	}, newThread.ID(), nil
}

// forEachIterationArgs builds the input of the first loop node for one iteration.
func (w *Workflow) forEachIterationArgs(forEachNodeID string, eachEdge *Edge, iterInput map[string]any) (map[string]any, error) {
	mappings := eachEdge.Input()
	if len(mappings) == 0 {
		return iterInput, nil
	}
	args := maps.Clone(iterInput)
	if args == nil {
		args = map[string]any{}
	}
	prefix := forEachNodeID + "."
	rest := make([]InputMapping, 0, len(mappings))
	for _, m := range mappings {
		if m.Source == SourceFlow && strings.HasPrefix(m.Variable, prefix) {
			if v, ok := iterInput[strings.TrimPrefix(m.Variable, prefix)]; ok {
				args[m.MapTo] = v
			}
			continue
		}
		rest = append(rest, m)
	}
	mapped, err := w.inputMapping(eachEdge, rest)
	maps.Copy(args, mapped)
	return args, err
}

// CompleteForEach marks the foreach node as complete by recording the aggregated
// results in the audit log.  After this call, Next(forEachThreadID) will route
// to the "done" output edge because the conditional output field "_foreach_phase"
// is set to "done".
func (w *Workflow) CompleteForEach(forEachExecID workflow.ExecID, results []any) {
	aggregated := map[string]any{
		"_foreach_phase": "done",
		"results":        results,
	}
	w.SetResultFor(forEachExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(aggregated),
	})
}

// LastResultForThread returns the output data from the last function executed
// on the given thread, or nil if the thread does not exist or has no result.
func (w *Workflow) LastResultForThread(threadID uint16) any {
	t := w.threads.Get(threadID)
	if t == nil {
		return nil
	}
	entry, exists := w.auditLog.Get(t.CurrentExecID().String())
	if !exists || entry.Result == nil {
		return nil
	}
	return entry.Result.Output.Data
}

// EndForEachIteration returns the result of an iteration that ended and frees its thread, so that a loop
// of any length only keeps the threads that run.
func (w *Workflow) EndForEachIteration(threadID uint16) any {
	result := w.LastResultForThread(threadID)
	w.threads.Remove(threadID)
	delete(w.stepKeys.iterations, threadID)
	return result
}

// findNamedOutputEdge returns the first output edge of node whose condition name
// matches edgeName, or nil if no such edge exists.
func findNamedOutputEdge(node *Node, edgeName string) *Edge {
	for _, edge := range node.OutputEdges() {
		if edge.Condition() != nil && edge.Condition().Name == edgeName {
			return edge
		}
	}
	return nil
}

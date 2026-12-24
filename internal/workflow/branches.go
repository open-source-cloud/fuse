package workflow

import (
	"reflect"
	"slices"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func hasConditions(node *Node) bool {
	return slices.ContainsFunc(node.OutputEdges(), func(e *Edge) bool { return e.Condition() != nil })
}

// inLoop reports whether a branch of the node leads back to it.
func inLoop(node *Node) bool {
	return slices.ContainsFunc(node.OutputEdges(), func(e *Edge) bool { return canReach(e.To(), node) })
}

// branchGroups splits the output edges of a node, in a stable order, into groups. The edges of a group
// of two or more get a thread each, and a group of one continues the thread of the node. Edges are
// grouped by condition name, unless edges of two groups can be followed together: then all of them
// form one group, because two steps cannot run at the same time on one thread.
func branchGroups(node *Node) [][]*Edge {
	var names []string
	groups := map[string][]*Edge{}
	for _, edge := range node.OutputEdges() {
		name := ""
		if edge.Condition() != nil {
			name = edge.Condition().Name
		}
		if _, seen := groups[name]; !seen {
			names = append(names, name)
		}
		groups[name] = append(groups[name], edge)
	}
	for i, name := range names {
		for _, other := range names[i+1:] {
			if anyFollowedTogether(node, groups[name], groups[other]) {
				return [][]*Edge{node.OutputEdges()}
			}
		}
	}
	ordered := make([][]*Edge, 0, len(names))
	for _, name := range names {
		ordered = append(ordered, groups[name])
	}
	return ordered
}

func anyFollowedTogether(node *Node, left, right []*Edge) bool {
	for _, a := range left {
		for _, b := range right {
			if canFollowTogether(node, a, b) {
				return true
			}
		}
	}
	return false
}

// canFollowTogether reports whether one result of the node can lead to both edges. An expression is
// only known at run time, so it counts as one that can match with any other condition.
func canFollowTogether(node *Node, a, b *Edge) bool {
	if a.schema.OnError || b.schema.OnError {
		return false
	}
	if node.functionMetadata != nil && !node.IsConditional() {
		return true // conditions are ignored
	}
	ca, cb := a.Condition(), b.Condition()
	if (ca != nil && ca.Type == ConditionDefault) || (cb != nil && cb.Type == ConditionDefault) {
		return false // only followed when nothing else is
	}
	if ca == nil || cb == nil || ca.Type == ConditionExpression || cb.Type == ConditionExpression {
		return true
	}
	return reflect.DeepEqual(ca.Value, cb.Value)
}

// joinReady reports whether a node can start: each branch that leads to it has arrived, or can no longer
// arrive because its condition did not match. current is the thread that arrives now, and starting has
// the nodes that start in the same step.
func (w *Workflow) joinReady(node *Node, current *thread, starting []*Node) bool {
	neverStarted := false
	for _, id := range node.parentThreads {
		parent := w.threads.Get(id)
		if parent == nil {
			neverStarted = true
			continue
		}
		if parent.State() != ThreadFinished {
			return false
		}
	}
	if !neverStarted {
		return true
	}
	for _, active := range slices.Concat(starting, w.activeNodes(current)) {
		if active != node && canReach(active, node) {
			return false
		}
	}
	return true
}

// activeNodes returns the nodes that are running or waiting on the other threads, outside of ForEach
// iterations.
func (w *Workflow) activeNodes(current *thread) []*Node {
	var nodes []*Node
	for _, t := range w.threads.All() {
		if t == current || t.State() == ThreadFinished || t.isIteration() {
			continue
		}
		if node, _ := w.currentNodeOf(t); node != nil {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

func (w *Workflow) currentNodeOf(t *thread) (*Node, *AuditLogEntry) {
	entry, exists := w.auditLog.Get(t.CurrentExecID().String())
	if !exists {
		return nil, nil
	}
	node, err := w.graph.FindNode(entry.FunctionNodeID)
	if err != nil {
		return nil, nil
	}
	return node, entry
}

func canReach(from, to *Node) bool {
	seen := map[*Node]bool{from: true}
	queue := []*Node{from}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		if node == to {
			return true
		}
		for _, edge := range node.OutputEdges() {
			if next := edge.To(); !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

// startWaitingJoins runs when a thread stops. Another branch may be waiting at a join for this one, which
// ended somewhere else, so the join can start now.
func (w *Workflow) startWaitingJoins(stopped *thread) workflowactions.Action {
	if stopped.isIteration() {
		return &workflowactions.NoopAction{}
	}
	var actions []*workflowactions.RunFunctionAction
	for _, t := range w.threads.All() {
		if t.State() != ThreadFinished || t.isIteration() {
			continue
		}
		node, entry := w.currentNodeOf(t)
		if node == nil || entry.Result == nil || entry.Result.Output.Status != workflow.FunctionSuccess {
			continue
		}
		for _, edge := range w.filterOutputEdgesByConditionals(node, w.aggregatedOutput) {
			join := edge.To()
			if len(join.parentThreads) > 0 && w.threads.Get(join.thread) == nil && w.joinReady(join, t, nil) {
				actions = append(actions, w.newRunFunctionAction(t, edge))
			}
		}
	}
	switch len(actions) {
	case 0:
		return &workflowactions.NoopAction{}
	case 1:
		return actions[0]
	default:
		return &workflowactions.RunParallelFunctionsAction{Actions: actions}
	}
}

// edgeTaken reports whether the run followed an edge into a join, so a join does not get inputs from a
// branch that did not run.
func (w *Workflow) edgeTaken(edge *Edge) bool {
	if w.auditLog == nil {
		return true
	}
	entry, ran := w.auditLog.LastFor(edge.From().ID())
	if !ran {
		return false
	}
	failed := entry.Result != nil && entry.Result.Output.Status != workflow.FunctionSuccess
	if edge.schema.OnError {
		return entry.Result == nil || failed // a replayed failure has no result
	}
	return !failed && slices.Contains(w.filterOutputEdgesByConditionals(edge.From(), w.aggregatedOutput), edge)
}

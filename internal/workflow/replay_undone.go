package workflow

import (
	"maps"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// undoneSteps follows a journal and keeps which steps were undone (ADR-0095). Their results describe
// something that is no longer there, so a replay runs them again.
type undoneSteps struct {
	// nodes has the steps that were undone, and the loops around them.
	nodes map[string]bool
	// execs has the execution each saved result comes from.
	execs map[*workflow.FunctionResult]string

	undone  map[string]bool   // by the exec ID of the step
	undoes  map[string]string // the step each undo is for, by exec IDs
	loops   map[uint16]string // the loop that runs an iteration on a thread
	loopsOf map[string]string // the loop around a step
}

func newUndoneSteps() *undoneSteps {
	return &undoneSteps{
		nodes:   map[string]bool{},
		execs:   map[*workflow.FunctionResult]string{},
		undone:  map[string]bool{},
		undoes:  map[string]string{},
		loops:   map[uint16]string{},
		loopsOf: map[string]string{},
	}
}

func (u *undoneSteps) read(entry *JournalEntry) {
	switch entry.Type {
	case JournalThreadCreated:
		delete(u.loops, entry.ThreadID)
	case JournalForEachIterationStarted:
		u.loops[entry.ThreadID], _ = entry.Data[journalLoop].(string)
	case JournalStepStarted:
		if loopID := u.loops[entry.ThreadID]; loopID != "" {
			u.loopsOf[entry.FunctionNodeID] = loopID
		}
	case JournalUndoStarted:
		u.undoes[entry.ExecID], _ = entry.Data[undoneStep].(string)
	case JournalUndoCompleted:
		u.undone[u.undoes[entry.ExecID]] = true
		for nodeID := entry.FunctionNodeID; nodeID != "" && !u.nodes[nodeID]; nodeID = u.loopsOf[nodeID] {
			u.nodes[nodeID] = true
		}
	}
}

// forget drops the saved results of what was undone. A loop counts when any step in it was.
func (u *undoneSteps) forget(s *replaySource) {
	loops := map[string]bool{}
	for nodeID := range u.nodes {
		loops[u.loopsOf[nodeID]] = true
	}
	wasUndone := func(nodeID string, result *workflow.FunctionResult) bool {
		return loops[nodeID] || u.undone[u.execs[result]]
	}
	maps.DeleteFunc(s.saved, wasUndone)
	maps.DeleteFunc(s.before, wasUndone)
}

// withoutLater leaves out the steps that run anyway because they come after one that was undone. On a
// cycle the first to start stays.
func (u *undoneSteps) withoutLater(graph *Graph, order, starts []string) []string {
	after := map[string]map[string]bool{}
	for _, nodeID := range starts {
		after[nodeID] = graph.reachableFrom([]string{nodeID})
	}
	return slices.DeleteFunc(slices.Clone(starts), func(nodeID string) bool {
		return slices.ContainsFunc(starts, func(other string) bool {
			if other == nodeID || !u.nodes[other] || !after[other][nodeID] {
				return false
			}
			return !after[nodeID][other] || slices.Index(order, other) < slices.Index(order, nodeID)
		})
	})
}

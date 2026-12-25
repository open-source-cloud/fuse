package workflow_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// randomGraph turns bytes into a workflow without loops: each node after the first follows one or two
// nodes before it. The same bytes always give the same workflow.
func randomGraph(t *testing.T, shape []byte) *workflow.Graph {
	t.Helper()
	const most = 8
	schema := &workflow.GraphSchema{ID: "random", Name: "random", Nodes: []*workflow.NodeSchema{{ID: "n0", Function: "fuse/pkg/debug/nil"}}}
	connect := func(from, to int) {
		schema.Edges = append(schema.Edges, &workflow.EdgeSchema{
			ID: fmt.Sprintf("e%d-%d", from, to), From: fmt.Sprintf("n%d", from), To: fmt.Sprintf("n%d", to),
		})
	}
	for i, b := range shape[:min(len(shape), most-1)] {
		to := i + 1
		schema.Nodes = append(schema.Nodes, &workflow.NodeSchema{ID: fmt.Sprintf("n%d", to), Function: "fuse/pkg/debug/nil"})
		first, second := int(b&0x0f)%to, int(b>>4)%to
		connect(first, to)
		if second != first {
			connect(second, to)
		}
	}
	graph, err := workflow.NewGraph(schema)
	if err != nil {
		t.Skip(err)
	}
	return graph
}

// runs lists what an action runs.
func runs(action workflowactions.Action) []*workflowactions.RunFunctionAction {
	switch action := action.(type) {
	case *workflowactions.RunFunctionAction:
		return []*workflowactions.RunFunctionAction{action}
	case *workflowactions.RunParallelFunctionsAction:
		return action.Actions
	}
	return nil
}

// drive runs a workflow to its end and returns the nodes that ran. stored is called each time the
// engine could have been stopped with a journal like the one it is given.
func drive(t *testing.T, wf *workflow.Workflow, action workflowactions.Action, order byte, stored func([]workflow.JournalEntry)) map[string]int {
	t.Helper()
	success := pkgwf.NewFunctionResultSuccess()
	ran := map[string]int{}
	queue := runs(action)
	for steps := 0; len(queue) > 0; steps++ {
		require.Less(t, steps, 1000, "the workflow does not end")
		i := int(order) % len(queue) // parallel branches end in any order
		run := queue[i]
		queue = append(queue[:i:i], queue[i+1:]...)
		entry, found := wf.AuditLog().Get(run.FunctionExecID.String())
		require.True(t, found)
		ran[entry.FunctionNodeID]++
		wf.SetResultFor(run.FunctionExecID, &success)
		stored(wf.Journal().Entries()) // versions up to v0.37.0 stored the end of a sleep alone
		queue = append(queue, runs(wf.Next(run.ThreadID))...)
		stored(wf.Journal().Entries())
	}
	require.True(t, wf.AllThreadsFinished(), "nothing runs and the workflow did not end")
	return ran
}

// A replica can stop at any moment. Whatever the workflow and the moment, the replica that takes it
// over brings it to its end, each node runs as often as it would have, and no step that is stored as
// ended runs again.
func FuzzResume_stoppedAnywhere_endsAsIfNothingHappened(f *testing.F) {
	f.Add([]byte{0}, byte(0))
	f.Add([]byte{0, 1, 2}, byte(0))                   // one after the other
	f.Add([]byte{0, 0, 0x21}, byte(1))                // a fork that joins
	f.Add([]byte{0, 0, 0, 0x32, 0x41, 0x54}, byte(3)) // joins of joins
	f.Fuzz(func(t *testing.T, shape []byte, order byte) {
		whole := workflow.New(pkgwf.NewID(), randomGraph(t, shape), "")
		var journals [][]workflow.JournalEntry
		want := drive(t, whole, whole.Trigger(), order, func(entries []workflow.JournalEntry) {
			journals = append(journals, append([]workflow.JournalEntry(nil), entries...))
		})

		for _, journal := range journals {
			ended := map[string]int{}
			for _, entry := range journal {
				if entry.Type == workflow.JournalStepCompleted {
					ended[entry.FunctionNodeID]++
				}
			}
			resumed := workflow.New(whole.ID(), randomGraph(t, shape), "")
			resumed.Journal().LoadFrom(journal)

			got := drive(t, resumed, resumed.Resume(), order, func([]workflow.JournalEntry) {})

			for node, times := range ended {
				got[node] += times
			}
			require.Equal(t, want, got, "stopped after %d journal entries", len(journal))
		}
	})
}

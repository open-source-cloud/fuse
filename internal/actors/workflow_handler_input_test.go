package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// A queue, a schedule or a parent workflow has nobody to answer with a 400, and the node that starts
// a saved workflow may know only its id. The input is checked for all of them.
func TestWorkflowHandler_Start_RefusesAnInputThatDoesNotFit(t *testing.T) {
	wrong := map[string]any{"year": "soon"}
	const reason = "the input does not fit the workflow: "
	tests := []struct {
		name    string
		args    map[string]any
		arrange func(wf *internalworkflow.Workflow)
	}{
		{name: "a trigger that nobody saved", args: wrong},
		{name: "a saved workflow, by its id", arrange: func(wf *internalworkflow.Workflow) { wf.Accept(wrong) }},
		{name: "a replay", arrange: func(wf *internalworkflow.Workflow) {
			wf.Journal().Append(internalworkflow.JournalEntry{Type: internalworkflow.JournalReplayInput, Input: wrong})
			wf.Journal().Append(internalworkflow.JournalEntry{Type: internalworkflow.JournalReplayStart, FunctionNodeID: "a"})
		}},
		{name: "a node that stopped before it saved the end", arrange: func(wf *internalworkflow.Workflow) {
			wf.Accept(wrong)
			wf.Journal().Append(internalworkflow.JournalEntry{
				Type: internalworkflow.JournalStateChanged, State: internalworkflow.StateError, Data: map[string]any{"error": reason + "year"},
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
				ID: "typed", Name: "Typed",
				Input: &internalworkflow.DataContract{Schema: []byte(`{"type":"object","properties":{"year":{"type":"integer"}}}`)},
				Nodes: []*internalworkflow.NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "b", Function: "fuse/pkg/debug/nil"}},
				Edges: []*internalworkflow.EdgeSchema{{ID: "e", From: "a", To: "b"}},
			})
			require.NoError(t, err)
			handler, saves := newTerminalHandler(t)
			spy := &notifierSpy{repo: saves}
			handler.failureNotifier = spy
			handler.contracts = contract.NewChecker(nil)
			handler.graphService = typedGraph{oneGraph{GraphService: services.NewGraphService(repositories.NewMemoryGraphRepository(), packages.NewPackageRegistry()), graph: graph}}
			handler.claimRepo = repositories.NewMemoryClaimRepository()
			handler.startSlots = make(chan struct{}, 1)
			id := workflow.NewID()
			if tt.arrange != nil {
				wf := internalworkflow.New(id, graph, "default")
				tt.arrange(wf)
				require.NoError(t, handler.workflowRepository.Create(wf))
				require.NoError(t, handler.journalRepo.Append(id.String(), wf.Journal().Entries()...))
			}
			handler.workflow = nil

			// Act
			err = handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{schemaID: "typed", workflowID: id, input: tt.args}})

			// Assert
			require.NoError(t, err)
			assert.Equal(t, internalworkflow.StateError, saves.state)
			require.Len(t, spy.recorded, 1)
			assert.Contains(t, spy.recorded[0].reason, reason)
			assert.Contains(t, spy.recorded[0].reason, "year")
			assert.Empty(t, spy.recorded[0].nodeID)
			_, started := internalworkflow.TriggerInput(handler.workflow.Journal().Entries())
			assert.False(t, started, "no step may run")
		})
	}
}

type typedGraph struct{ oneGraph }

func (typedGraph) EnsureNodeMetadata(*internalworkflow.Graph) error { return nil }

package agentworkflows

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

const schemaJSON = `{"id":"agent-1-a","name":"a","nodes":[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"b","function":"fuse/pkg/debug/nil"}],
	"edges":[{"id":"e","from":"start","to":"b","input":[{"source":"schema","value":5,"mapTo":"x"}]}],"metadata":{"k":"v"},"timeout":{"total":"5m0s"},"onFailure":{"notify":[]}}`

func newStore() *Store {
	graphs := repositories.NewMemoryGraphRepository()
	runs := repositories.NewMemoryWorkflowRepository()
	return NewStore(services.NewGraphService(graphs, nil), services.NewSchemaSwitch(graphs, repositories.NewMemoryScheduleRepository(runs)),
		runs, repositories.NewMemoryTraceRepository(), repositories.NewMemoryJournalRepository())
}

func TestStore_KeepsSchemas(t *testing.T) {
	s := newStore()
	missing, err := s.Find("agent-1-a")
	require.NoError(t, err)
	require.Nil(t, missing)
	require.NoError(t, s.Save("agent-1-a", []byte(schemaJSON), "Written by the agent"))

	found, err := s.Find("agent-1-a")
	require.NoError(t, err)
	assert.JSONEq(t, schemaJSON, string(found), "a schema comes back as it was, or the agent takes it for changed")
	versions, err := s.graphs.ListVersions("agent-1-a")
	require.NoError(t, err)
	assert.Equal(t, "Written by the agent", versions[0].Comment)

	own, err := s.List("agent-1-")
	require.NoError(t, err)
	assert.Len(t, own, 1)
	others, err := s.List("agent-2-")
	require.NoError(t, err)
	assert.Empty(t, others)

	require.NoError(t, s.Delete("agent-1-a"))
	found, err = s.Find("agent-1-a")
	require.NoError(t, err)
	assert.Nil(t, found)
}

func TestStore_KeepsATriggerAsTheEngineWroteIt(t *testing.T) {
	for name, trigger := range map[string]string{
		"schedule": `{"type":"cron","cron":{"expression":"0 8 * * *","timezone":"UTC","input":{"a":1},"environment":"staging","overlap":"skip"}}`,
		"webhook":  `{"type":"webhook","webhook":{"path":"/agent-1-a","environment":"staging","auth":{"type":"bearer","token":"{{secret:T}}"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newStore()
			schema := strings.Replace(schemaJSON, `"onFailure":{"notify":[]}`, `"triggerConfig":`+trigger, 1)
			problems, err := s.Check("agent-1-a", []byte(schema))
			require.NoError(t, err)
			require.Empty(t, problems)
			require.NoError(t, s.Save("agent-1-a", []byte(schema), ""))
			found, err := s.Find("agent-1-a")
			require.NoError(t, err)
			assert.JSONEq(t, schema, string(found))
		})
	}
}

func TestStore_CheckTellsErrorsFromWarnings(t *testing.T) {
	problems, err := newStore().Check("agent-1-a", []byte(`{"id":"agent-1-a","name":"a","nodes":[],"edges":[{"id":"e","from":"x","to":"y"}]}`))
	require.NoError(t, err)
	require.NotEmpty(t, problems)
	assert.True(t, problems[0].Error)
	assert.NotEmpty(t, problems[0].Message)
}

func TestStore_Run(t *testing.T) {
	s := newStore()
	run, err := s.Run("nope")
	require.NoError(t, err)
	require.Nil(t, run)

	schema, err := workflow.NewGraphSchemaFromJSON([]byte(schemaJSON))
	require.NoError(t, err)
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, s.runs.Save(workflow.New("run-1", graph, "staging")))
	require.NoError(t, s.journals.Append("run-1", workflow.JournalEntry{
		Sequence: 1, Type: workflow.JournalStateChanged, State: workflow.StateUntriggered, Input: map[string]any{"n": 1},
	}))
	reason, output := "refused", pkgwf.NewFunctionSuccessOutput(map[string]any{"ok": true})
	require.NoError(t, s.traces.Save(&workflow.ExecutionTrace{WorkflowID: "run-1", SchemaID: "agent-1-a", Error: &reason, Steps: []workflow.ExecutionStepTrace{
		{FunctionNodeID: "start", Status: "completed", Output: &output}, {FunctionNodeID: "b", Status: "failed", Error: &reason},
	}}))

	run, err = s.Run("run-1")

	require.NoError(t, err)
	assert.Equal(t, "agent-1-a", run.SchemaID)
	assert.Equal(t, "staging", run.Environment)
	assert.True(t, run.HasInput)
	assert.Equal(t, map[string]any{"n": 1}, run.Input)
	assert.Equal(t, reason, run.Error)
	require.Len(t, run.Steps, 2)
	assert.Equal(t, map[string]any{"ok": true}, run.Steps[0].Output)
	assert.Equal(t, reason, run.Steps[1].Error)
	listed, err := s.Runs("agent-1-a", "staging", 5)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	elsewhere, err := s.Runs("agent-1-a", "production", 5)
	require.NoError(t, err)
	assert.Empty(t, elsewhere)
}

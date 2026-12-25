package services_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

type switchFixture struct {
	services.SchemaSwitch
	graphs    repositories.GraphRepository
	schedules repositories.ScheduleRepository
	workflows repositories.WorkflowRepository
}

func newSwitchFixture() *switchFixture {
	f := &switchFixture{graphs: repositories.NewMemoryGraphRepository(), workflows: repositories.NewMemoryWorkflowRepository()}
	f.schedules = repositories.NewMemoryScheduleRepository(f.workflows)
	f.SchemaSwitch = services.NewSchemaSwitch(f.graphs, f.schedules)
	return f
}

func (f *switchFixture) save(t *testing.T, id string, change func(*workflow.GraphSchema)) {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = id
	if change != nil {
		change(schema)
	}
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, f.graphs.Save(graph))
}

// startsChild makes the last step of a schema start the workflow "child".
func startsChild(schema *workflow.GraphSchema) {
	last := schema.Edges[len(schema.Edges)-1]
	for _, node := range schema.Nodes {
		if node.ID == last.To {
			node.Function = system.SubWorkflowFullFunctionID
		}
	}
	last.Input = []workflow.InputMapping{{Source: workflow.SourceSchema, Value: "child", MapTo: "schemaId"}}
}

// undoesWithChild makes the undo of the last step start the workflow "child".
func undoesWithChild(schema *workflow.GraphSchema) {
	schema.Nodes[len(schema.Nodes)-1].Undo = &workflow.UndoConfig{
		Function: system.SubWorkflowFullFunctionID,
		Input:    []workflow.InputMapping{{Source: workflow.SourceSchema, Value: "child", MapTo: "schemaId"}},
	}
}

func TestSchemaSwitch_DisableAndEnable(t *testing.T) {
	f := newSwitchFixture()
	f.save(t, "child", nil)
	f.save(t, "parent", startsChild)

	state, err := f.Disable("child", "maintenance")
	require.NoError(t, err)
	require.NotNil(t, state.Disabled)
	assert.Equal(t, "maintenance", state.Disabled.Reason)
	assert.Equal(t, []string{"parent"}, state.UsedBy)

	again, err := f.Disable("child", "other")
	require.NoError(t, err)
	assert.Equal(t, state.Disabled, again.Disabled)

	for range 2 {
		state, err = f.Enable("child")
		require.NoError(t, err)
		assert.Nil(t, state.Disabled)
	}
}

func TestSchemaSwitch_Refusals(t *testing.T) {
	f := newSwitchFixture()
	f.save(t, "child", nil)

	_, err := f.Disable("child", strings.Repeat("é", 501))
	require.ErrorIs(t, err, services.ErrInvalidDisableReason)
	_, err = f.Disable("child", strings.Repeat("é", 500))
	require.NoError(t, err)

	_, err = f.Disable("missing", "")
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)
	_, err = f.Enable("missing")
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)
	require.ErrorIs(t, f.Delete("missing", true), repositories.ErrGraphNotFound)
}

func TestSchemaSwitch_DeleteWhileOthersStartIt(t *testing.T) {
	f := newSwitchFixture()
	f.save(t, "child", nil)
	f.save(t, "parent", startsChild)
	f.save(t, "undoer", undoesWithChild)

	var inUse *services.SchemaInUseError
	require.ErrorAs(t, f.Delete("child", false), &inUse)
	assert.ElementsMatch(t, []string{"parent", "undoer"}, inUse.UsedBy)
	_, err := f.graphs.FindByID("child")
	require.NoError(t, err)

	require.NoError(t, f.Delete("child", true))
	require.ErrorIs(t, f.Delete("child", true), repositories.ErrGraphNotFound)
}

func TestSchemaSwitch_DeleteAWorkflowThatStartsItself(t *testing.T) {
	f := newSwitchFixture()
	f.save(t, "child", startsChild)

	assert.NoError(t, f.Delete("child", false))
}

func TestSchemaSwitch_EnableSkipsWhatTheScheduleMissed(t *testing.T) {
	for name, paused := range map[string]bool{"running schedule": false, "paused schedule": true} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchFixture()
			f.save(t, "daily", func(schema *workflow.GraphSchema) {
				schema.TriggerConfig = &workflow.TriggerConfig{Type: workflow.TriggerCron, Cron: &workflow.CronConfig{
					Expression: "0 6 * * *", Timezone: "UTC", CatchUp: workflow.CatchUpAll,
				}}
			})
			old := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
			_, err := f.schedules.Create(&schedule.State{SchemaID: "daily", Expression: "0 6 * * *", Timezone: "UTC", Cursor: old})
			require.NoError(t, err)
			if paused {
				_, err = f.schedules.Pause("daily", "", old)
				require.NoError(t, err)
			}
			_, err = f.Disable("daily", "")
			require.NoError(t, err)

			_, err = f.Enable("daily")
			require.NoError(t, err)

			state, err := f.schedules.Get("daily")
			require.NoError(t, err)
			assert.Equal(t, paused, state.Paused())
			if paused {
				assert.Equal(t, old, state.Cursor, "resume decides about the time it was paused")
			} else {
				assert.WithinDuration(t, time.Now(), state.Cursor, 25*time.Hour)
				assert.True(t, state.Cursor.After(old))
			}
		})
	}
}

func TestWorkflowAcceptor_ClosedSchemaAcceptsNothing(t *testing.T) {
	f := newSwitchFixture()
	f.save(t, "orders", nil)
	acceptor := services.NewWorkflowAcceptor(&config.Config{}, newGraphServiceOn(t, f.graphs), f.workflows, repositories.NewMemoryClaimRepository())
	first := pkgwf.NewID()

	_, err := f.Disable("orders", "")
	require.NoError(t, err)
	require.ErrorIs(t, acceptor.Accept("orders", first, nil, ""), services.ErrSchemaDisabled)
	require.NoError(t, f.Delete("orders", false))
	require.ErrorIs(t, acceptor.Accept("orders", first, nil, ""), repositories.ErrGraphNotFound)

	assert.False(t, f.workflows.Exists(first.String()))
}

func TestGraphService_DeletedSchema(t *testing.T) {
	f := newSwitchFixture()
	graphs := newGraphServiceOn(t, f.graphs)
	schema := mocks.SmallTestGraphSchema()
	for range 2 {
		_, err := graphs.Upsert(schema.ID, schema)
		require.NoError(t, err)
	}
	require.NoError(t, f.Delete(schema.ID, false))

	require.ErrorIs(t, graphs.SetActiveVersion(schema.ID, 1), repositories.ErrGraphNotFound)
	_, err := graphs.Rollback(schema.ID, 1, "")
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)
	versions, err := graphs.ListVersions(schema.ID)
	require.NoError(t, err)
	assert.Len(t, versions, 2, "past executions need them")

	saved, err := graphs.Upsert(schema.ID, schema)
	require.NoError(t, err)
	assert.Nil(t, saved.Disabled())
	history, err := graphs.GetVersionHistory(schema.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, history.ActiveVersion)
}

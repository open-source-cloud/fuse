package services_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// failingJournals answers every read with err when it is set.
type failingJournals struct {
	repositories.JournalRepository
	err error
}

func (j *failingJournals) LoadAll(id string) ([]workflow.JournalEntry, error) {
	if j.err != nil {
		return nil, j.err
	}
	return j.JournalRepository.LoadAll(id)
}

type replayFixture struct {
	services.ReplayService
	graphs    services.GraphService
	workflows repositories.WorkflowRepository
	journals  *failingJournals
	repo      repositories.ReplayRepository
}

func newReplayFixture(t *testing.T) *replayFixture {
	t.Helper()
	registry := packages.NewPackageRegistry()
	internal := packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil)
	require.NoError(t, services.NewPackageService(repositories.NewMemoryPackageRepository(), registry, internal).RegisterInternalPackages())
	f := &replayFixture{
		graphs:    services.NewGraphService(repositories.NewMemoryGraphRepository(), registry),
		workflows: repositories.NewMemoryWorkflowRepository(),
		journals:  &failingJournals{JournalRepository: repositories.NewMemoryJournalRepository()},
	}
	f.repo = repositories.NewMemoryReplayRepository(f.workflows, f.journals)
	f.ReplayService = services.NewReplayService(f.graphs, f.workflows, f.journals, f.repo, contract.NewChecker(nil))
	f.saveSchema(t, "test")
	return f
}

func (f *replayFixture) saveSchema(t *testing.T, id string) {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = id
	_, err := f.graphs.Upsert(id, schema)
	require.NoError(t, err)
}

// execution saves an execution that ended right after it started.
func (f *replayFixture) execution(t *testing.T, schemaID string, state workflow.State) string {
	t.Helper()
	graph, err := f.graphs.FindByID(schemaID)
	require.NoError(t, err)
	wf := workflow.New(pkgwf.NewID(), graph, "staging")
	wf.SetTriggerInput(map[string]any{"day": "monday"})
	wf.Trigger()
	wf.SetState(state)
	require.NoError(t, f.workflows.Create(wf))
	require.NoError(t, f.journals.Append(wf.ID().String(), wf.Journal().Entries()...))
	return wf.ID().String()
}

func (f *replayFixture) claimed(t *testing.T, sourceIDs ...string) (repositories.ReplayBatch, []repositories.ReplayItem) {
	t.Helper()
	batch, selected, err := f.PrepareBatch(services.ReplayBatchRequest{
		WorkflowIDs: sourceIDs, Filter: repositories.ReplaySourceFilter{SchemaID: "test"},
	})
	require.NoError(t, err)
	require.NoError(t, f.repo.CreateBatch(*batch, selected))
	items, err := f.repo.ClaimItems(batch.ID, len(sourceIDs))
	require.NoError(t, err)
	return *batch, items
}

func (f *replayFixture) item(t *testing.T, batchID string) repositories.ReplayItem {
	t.Helper()
	items, err := f.repo.FindBatchItems(batchID, 0, 1)
	require.NoError(t, err)
	require.Len(t, items, 1)
	return items[0]
}

func TestReplayService_Prepare(t *testing.T) {
	f := newReplayFixture(t)
	source := f.execution(t, "test", workflow.StateError)

	replay, err := f.Prepare(source, "", workflow.ReplayOptions{})
	require.NoError(t, err)
	assert.Equal(t, "test", replay.SchemaID)
	assert.Equal(t, 1, replay.SchemaVersion)
	assert.Equal(t, "staging", replay.Environment, "it runs where the source ran")
	id := pkgwf.NewID()
	require.NoError(t, f.Save(replay, id))

	saved, err := f.workflows.Get(id.String())
	require.NoError(t, err)
	assert.Equal(t, workflow.StateUntriggered, saved.State())
	entries, err := f.journals.LoadAll(id.String())
	require.NoError(t, err)
	assert.Equal(t, replay.Plan.Entries, entries)
}

// The execution ran before the workflow declared its input.
func TestReplayService_Prepare_ChecksTheTriggerInput(t *testing.T) {
	const required = `{"type":"object","required":["day"],"properties":{"day":{"type":"string"}}}`
	f := newReplayFixture(t)
	source := f.execution(t, "test", workflow.StateFinished)
	typed := mocks.SmallTestGraphSchema()
	typed.ID = "test"
	typed.Input = &workflow.DataContract{Schema: []byte(required)}
	_, err := f.graphs.Upsert("test", typed)
	require.NoError(t, err)

	_, err = f.Prepare(source, "", workflow.ReplayOptions{})
	require.NoError(t, err, "its own input fits")

	_, err = f.Prepare(source, "", workflow.ReplayOptions{Input: map[string]any{"day": 1}})
	require.ErrorIs(t, err, workflow.ErrReplayInvalid)
	require.ErrorContains(t, err, "the input does not fit the workflow: day: ")

	_, err = f.Prepare(source, "1", workflow.ReplayOptions{Input: map[string]any{"day": 1}})
	require.NoError(t, err, "the version it ran on declares nothing")
}

func TestReplayService_Prepare_Refuses(t *testing.T) {
	f := newReplayFixture(t)
	ended := f.execution(t, "test", workflow.StateFinished)
	for name, tc := range map[string]struct {
		source, version string
		journalErr      error
		want            error
		message         string
	}{
		"missing execution":    {source: "missing", want: repositories.ErrWorkflowNotFound},
		"running execution":    {source: f.execution(t, "test", workflow.StateRunning), want: workflow.ErrReplayInvalid, message: "running"},
		"unknown version":      {source: ended, version: "9", want: workflow.ErrReplayInvalid, message: "no version 9"},
		"version is no number": {source: ended, version: "latest", want: workflow.ErrReplayInvalid, message: "must be"},
		"version not recorded": {source: ended, version: "original", want: workflow.ErrReplayInvalid, message: "not recorded"},
		"payload deleted": {
			source: ended, journalErr: fmt.Errorf("get: %w", objectstore.ErrObjectNotFound),
			want: workflow.ErrReplayInvalid, message: "was deleted",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.journals.err = tc.journalErr
			_, err := f.Prepare(tc.source, tc.version, workflow.ReplayOptions{})
			require.ErrorIs(t, err, tc.want)
			assert.ErrorContains(t, err, tc.message)
		})
	}
}

func TestReplayService_PrepareBatch(t *testing.T) {
	f := newReplayFixture(t)
	failed := f.execution(t, "test", workflow.StateError)
	f.execution(t, "test", workflow.StateFinished)
	filter := repositories.ReplaySourceFilter{SchemaID: "test"}

	batch, ids, err := f.PrepareBatch(services.ReplayBatchRequest{Filter: repositories.ReplaySourceFilter{SchemaID: "test", Status: "error"}})
	require.NoError(t, err)
	assert.Equal(t, []string{failed}, ids)
	assert.Equal(t, 1, batch.SchemaVersion, "a later version does not change a batch that started")

	batch, ids, err = f.PrepareBatch(services.ReplayBatchRequest{WorkflowIDs: []string{"b", "a", "b"}, Filter: filter, Version: "original"})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, ids)
	assert.Zero(t, batch.SchemaVersion)

	batch, _, err = f.PrepareBatch(services.ReplayBatchRequest{
		Filter: filter, Version: "original", Options: workflow.ReplayOptions{KeepResults: []string{"b", "a", "b"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, batch.Options.KeepResults, "a step is saved once per batch")
	_, _, err = f.PrepareBatch(services.ReplayBatchRequest{
		Filter: filter, Version: "original", Options: workflow.ReplayOptions{KeepResults: []string{strings.Repeat("a", 129)}},
	})
	require.ErrorIs(t, err, workflow.ErrReplayInvalid)

	_, _, err = f.PrepareBatch(services.ReplayBatchRequest{Filter: filter, Options: workflow.ReplayOptions{FromNode: "missing"}})
	require.ErrorIs(t, err, workflow.ErrReplayInvalid)
	_, _, err = f.PrepareBatch(services.ReplayBatchRequest{Filter: repositories.ReplaySourceFilter{SchemaID: "missing"}})
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)
	_, _, err = f.PrepareBatch(services.ReplayBatchRequest{Filter: filter, WorkflowIDs: []string{strings.Repeat("a", 37)}})
	require.ErrorIs(t, err, workflow.ErrReplayInvalid)
	many := make([]string, services.MaxReplayBatch+1)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	_, _, err = f.PrepareBatch(services.ReplayBatchRequest{Filter: filter, WorkflowIDs: many})
	assert.ErrorIs(t, err, workflow.ErrReplayInvalid)
}

func TestReplayService_StartItem(t *testing.T) {
	f := newReplayFixture(t)
	batch, items := f.claimed(t, f.execution(t, "test", workflow.StateFinished))

	replay, err := f.StartItem(batch, items[0])
	require.NoError(t, err)
	require.NotNil(t, replay)
	assert.Equal(t, repositories.ReplayItemStarted, f.item(t, batch.ID).State)

	replay, err = f.StartItem(batch, items[0])
	require.NoError(t, err)
	assert.Nil(t, replay, "a replay that another node saved is not started twice")
}

func TestReplayService_StartItem_SkipsWhatCannotRun(t *testing.T) {
	f := newReplayFixture(t)
	f.saveSchema(t, "other")
	for source, reason := range map[string]string{
		"missing": "does not exist",
		f.execution(t, "other", workflow.StateFinished): "schema other",
		f.execution(t, "test", workflow.StateRunning):   "running",
	} {
		batch, items := f.claimed(t, source)
		replay, err := f.StartItem(batch, items[0])
		require.NoError(t, err)
		assert.Nil(t, replay)
		item := f.item(t, batch.ID)
		assert.Equal(t, repositories.ReplayItemSkipped, item.State)
		assert.Contains(t, item.Reason, reason)
		assert.False(t, f.workflows.Exists(items[0].WorkflowID))
	}
}

func TestReplayService_StartItem_KeepsTheClaimWhenAStoreIsDown(t *testing.T) {
	f := newReplayFixture(t)
	batch, items := f.claimed(t, f.execution(t, "test", workflow.StateFinished))
	f.journals.err = errors.New("connection refused")

	_, err := f.StartItem(batch, items[0])

	require.ErrorContains(t, err, "connection refused")
	assert.Equal(t, repositories.ReplayItemClaimed, f.item(t, batch.ID).State, "it is tried again later")
}

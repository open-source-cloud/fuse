package testset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/internal/testset"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// busy counts what the idle tracker sees.
type busy struct{ running atomic.Int32 }

func (b *busy) WorkflowStarted() { b.running.Add(1) }
func (b *busy) WorkflowStopped() { b.running.Add(-1) }

// careful is the model that reads the message.
const careful = "careful"

// lab is an engine with a fake model behind the real AI functions, and a function with effects.
type lab struct {
	t        *testing.T
	service  *testset.Service
	params   testset.Params
	graphs   services.GraphService
	busy     *busy
	calls    atomic.Int32 // to the model
	effects  atomic.Int32
	hold     chan struct{} // when set, the model answers only after it is closed
	spending *repositories.MemorySpendRepository
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, busy: &busy{}, spending: repositories.NewMemorySpendRepository()}
	api := httptest.NewServer(http.HandlerFunc(l.model))
	t.Cleanup(api.Close)

	providers := llm.NewStaticRegistry(map[string]llm.Provider{
		"openrouter": llm.NewProvider(llm.Config{Name: "openrouter", APIKey: "k", BaseURL: api.URL, Model: "careless"}),
	}, "openrouter")
	guard, err := spend.NewGuard(l.spending, 0, 0, 0, nil)
	require.NoError(t, err)
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(spend.NewRegistry(providers, guard), registry, nil).List() {
		registry.Register(pkg)
	}
	registry.Register(l.testPackage())
	l.graphs = services.NewGraphService(repositories.NewMemoryGraphRepository(), registry, nil)
	l.params = testset.Params{
		Store: repositories.NewMemoryTestSetRepository(), Objects: objectstore.NewMemoryObjectStore(), Graphs: l.graphs,
		Packages: registry, Secrets: secrets.NewMemorySecretStore(), Environment: "default", Activity: l.busy,
	}
	l.service = l.replica()
	return l
}

// replica is another process on the same database and object store.
func (l *lab) replica() *testset.Service {
	s := testset.NewService(l.params)
	l.t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s
}

// model answers like OpenRouter. The careful model reads the message. The careless one says sales.
func (l *lab) model(w http.ResponseWriter, r *http.Request) {
	l.calls.Add(1)
	if l.hold != nil {
		select {
		case <-l.hold:
		case <-r.Context().Done():
			return
		}
	}
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &req)
	label, text := "sales", string(raw)
	switch {
	case strings.Contains(text, "nonsense"):
		label = "none of them"
	case req.Model == careful && strings.Contains(text, "invoice"):
		label = "billing"
	case req.Model == careful && strings.Contains(text, "broken"):
		label = "support"
	}
	answer, _ := json.Marshal(fmt.Sprintf(`{"label":%q,"confidence":0.9}`, label))
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":"1","object":"chat.completion","model":%q,
		"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%s}}],
		"usage":{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,"cost":0.001}}`, req.Model, answer)
}

func (l *lab) testPackage() *workflow.Package {
	metadata := workflow.FunctionMetadata{
		Transport: transport.Internal, Input: workflow.InputMetadata{CustomParameters: true},
		Output: workflow.OutputMetadata{Parameters: []workflow.ParameterSchema{{Name: "sizes", Type: "array"}}},
	}
	return workflow.NewPackage("test",
		workflow.NewFunction("send", metadata, func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			l.effects.Add(1)
			return workflow.NewFunctionResultSuccess(), nil
		}),
	)
}

func edge(from, to string, input ...internalworkflow.InputMapping) *internalworkflow.EdgeSchema {
	return &internalworkflow.EdgeSchema{ID: from + "-" + to, From: from, To: to, Input: input}
}

func fixed(name string, value any) internalworkflow.InputMapping {
	return internalworkflow.InputMapping{Source: internalworkflow.SourceSchema, Value: value, MapTo: name}
}

func flow(name, variable string) internalworkflow.InputMapping {
	return internalworkflow.InputMapping{Source: internalworkflow.SourceFlow, Variable: variable, MapTo: name}
}

// sortMail classifies a message and sends it to a team.
func sortMail() *internalworkflow.GraphSchema {
	return &internalworkflow.GraphSchema{
		ID: "sort-mail", Name: "Sort mail",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "sort", Function: "fuse/pkg/ai/classify"},
			{ID: "send", Function: "test/send"},
			{ID: "after", Function: "fuse/pkg/logic/sum"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			edge("start", "sort", flow("input", "start.message"), fixed("classes", []any{"billing", "support", "sales"}), fixed("model", "careless")),
			edge("sort", "send", flow("team", "sort.output.label")),
			edge("send", "after", flow("values", "send.sizes")),
		},
	}
}

func (l *lab) save(schema *internalworkflow.GraphSchema) {
	l.t.Helper()
	_, err := l.graphs.Upsert(schema.ID, schema)
	require.NoError(l.t, err)
}

func (l *lab) set(set testset.TestSet, examples ...testset.Example) {
	l.t.Helper()
	_, err := l.service.SaveSet(context.Background(), &set)
	require.NoError(l.t, err)
	_, err = l.service.SaveExamples(context.Background(), set.ID, examples)
	require.NoError(l.t, err)
}

func (l *lab) start(req testset.RunRequest) *testset.Run {
	l.t.Helper()
	run, err := l.service.StartRun(context.Background(), "mail", req)
	require.NoError(l.t, err)
	return run
}

func (l *lab) wait(runID string) *testset.RunReport {
	l.t.Helper()
	var report *testset.RunReport
	require.Eventually(l.t, func() bool {
		var err error
		report, err = l.service.FindRun(context.Background(), runID)
		require.NoError(l.t, err)
		return report.Status != testset.RunRunning
	}, 10*time.Second, 5*time.Millisecond)
	return report
}

func (l *lab) results(runID string) []testset.ExampleResult {
	l.t.Helper()
	page, err := l.service.ListResults(context.Background(), runID, "", 0, 100)
	require.NoError(l.t, err)
	return page.Items
}

func stepSet() testset.TestSet {
	return testset.TestSet{
		ID: "mail", SchemaID: "sort-mail", Step: "sort",
		Checks: []testset.Check{{Name: "team", Field: "output.label", Kind: testset.CheckLabel}},
	}
}

func message(id, text, team string) testset.Example {
	return testset.Example{ID: id, Input: map[string]any{"input": text}, Expected: map[string]any{"team": team}}
}

var mails = []testset.Example{
	message("a", "Where is my invoice?", "billing"),
	message("b", "The screen is broken", "support"),
	message("c", "I want to buy ten", "sales"),
	message("d", "The invoice is broken, call me", "support"),
}

func number(v float64) *float64 { return &v }

func TestRunScoresAStepAndComparesModels(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)

	base := l.wait(l.start(testset.RunRequest{Name: "today"}).ID)
	better := l.wait(l.start(testset.RunRequest{Overrides: []testset.Override{{Step: "sort", Input: "model", Value: careful}}}).ID)

	assert.Equal(t, testset.RunFinished, base.Status)
	assert.Equal(t, 1, base.SchemaVersion)
	assert.Equal(t, 4, base.Report.Done)
	assert.Equal(t, 1, base.Report.Passed)
	assert.Equal(t, 400, base.Report.PromptTokens)
	assert.Equal(t, 40, base.Report.CompletionTokens)
	assert.InDelta(t, 0.004, *base.Report.CostUSD, 1e-9)

	// The careful model gets a, b and c right, and takes d for billing.
	assert.Equal(t, 3, better.Report.Passed)
	assert.Equal(t, []testset.LabelScore{
		{Label: "billing", Expected: 1, TruePositives: 1, FalsePositives: 1, Precision: number(0.5), Recall: number(1), F1: number(2.0 / 3)},
		{Label: "sales", Expected: 1, TruePositives: 1, Precision: number(1), Recall: number(1), F1: number(1)},
		{Label: "support", Expected: 2, TruePositives: 1, FalseNegatives: 1, Precision: number(1), Recall: number(0.5), F1: number(2.0 / 3)},
	}, better.Report.Checks[0].Labels)

	got, err := l.service.Compare(context.Background(), base.ID, better.ID)
	require.NoError(t, err)
	assert.Equal(t, 4, got.Compared)
	assert.Equal(t, []string{"a", "b"}, got.Fixed)
	assert.Empty(t, got.Broken)
	assert.False(t, got.ChecksChanged)

	assert.Zero(t, l.effects.Load(), "a step test runs only the step")
	assert.Eventually(t, func() bool { return l.busy.running.Load() == 0 }, time.Second, time.Millisecond)
}

func TestCompareUsesOnlyTheExamplesOfBothRuns(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	first := l.wait(l.start(testset.RunRequest{}).ID)

	changed := message("a", "Another text", "sales")
	_, err := l.service.SaveExamples(context.Background(), "mail", []testset.Example{changed, message("new", "hello", "sales")})
	require.NoError(t, err)
	require.NoError(t, l.service.DeleteExample("mail", "b"))
	second := l.wait(l.start(testset.RunRequest{}).ID)

	got, err := l.service.Compare(context.Background(), first.ID, second.ID)

	require.NoError(t, err)
	assert.Equal(t, 2, got.Compared)
	assert.Equal(t, 3, got.LeftOut, "a changed, b is gone and new is new")
	assert.Equal(t, 2, got.Base.Report.Total)
	assert.Equal(t, 4, l.wait(first.ID).Report.Done, "the first run keeps its own examples")
}

func TestAWrongAnswerIsNotTheSameAsNoAnswer(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), message("ok", "hello", "sales"), message("bad", "nonsense", "sales"))

	report := l.wait(l.start(testset.RunRequest{}).ID)

	assert.Equal(t, testset.RunFinished, report.Status)
	assert.Equal(t, 1, report.Report.Errors)
	assert.Equal(t, 1, report.Report.Checks[0].Labels[0].FalseNegatives, "no answer counts as a missed label")
	bad := l.results(report.ID)[1]
	assert.Equal(t, testset.ResultError, bad.Status)
	assert.Contains(t, bad.Error, `step "sort" failed`)
	assert.Equal(t, "sales", bad.Checks[0].Expected)
	assert.Nil(t, bad.Checks[0].Actual)
	assert.Positive(t, bad.PromptTokens+int(*bad.CostUSD*1e6), "the calls were paid")
}

func TestWorkflowTestStopsBeforeTheStepsWithEffects(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	workflowSet := testset.TestSet{ID: "mail", SchemaID: "sort-mail", Checks: []testset.Check{
		{Name: "team", Field: "sort.output.label", Kind: testset.CheckLabel},
		{Name: "after", Field: "after.sum", Kind: testset.CheckEquals},
	}}
	l.set(workflowSet,
		testset.Example{ID: "early", Input: map[string]any{"message": "hi"}, Expected: map[string]any{"team": "sales"}},
		testset.Example{ID: "late", Input: map[string]any{"message": "hi"}, Expected: map[string]any{"after": 5.0}},
		testset.Example{
			ID: "mocked", Input: map[string]any{"message": "hi"}, Expected: map[string]any{"after": 5.0},
			Mocks: testset.Mocks{"send": {"sizes": []any{2.0, 3.0}}},
		},
	)

	report := l.wait(l.start(testset.RunRequest{}).ID)

	got := l.results(report.ID)
	assert.Equal(t, testset.ResultPassed, got[0].Status, got[0].Error)
	assert.Equal(t, []string{"send"}, got[0].NotRun)
	assert.Equal(t, testset.ResultError, got[1].Status)
	assert.Contains(t, got[1].Error, "Add its output to mocks")
	assert.Equal(t, testset.ResultPassed, got[2].Status, "%+v", got[2])
	assert.Empty(t, got[2].NotRun)
	assert.Zero(t, l.effects.Load())
}

func TestWorkflowWithALoopAndWaits(t *testing.T) {
	l := newLab(t)
	l.save(&internalworkflow.GraphSchema{
		ID: "sort-mail", Name: "Loop",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "loop", Function: "system/foreach"},
			{ID: "sort", Function: "fuse/pkg/ai/classify"},
			{ID: "nap", Function: "system/sleep"},
			{ID: "done", Function: "fuse/pkg/debug/nil"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			edge("start", "loop", flow("items", "start.mails"), fixed("concurrency", 2)),
			{ID: "each", From: "loop", To: "sort", Conditional: &internalworkflow.EdgeCondition{Name: "each"}, Input: []internalworkflow.InputMapping{
				flow("input", "loop.item"), fixed("classes", []any{"billing", "support", "sales"}), fixed("model", careful),
			}},
			edge("sort", "nap", fixed("duration", "1h")),
			{ID: "end", From: "loop", To: "done", Conditional: &internalworkflow.EdgeCondition{Name: "done"}, Input: []internalworkflow.InputMapping{flow("results", "loop.results")}},
		},
	})
	set := testset.TestSet{ID: "mail", SchemaID: "sort-mail", Checks: []testset.Check{
		{Name: "all", Field: "loop.results", Kind: testset.CheckEquals},
	}}
	l.set(set,
		testset.Example{ID: "three", Input: map[string]any{"mails": []any{"my invoice", "it is broken", "buy"}}, Expected: map[string]any{"all": "x"}},
		testset.Example{ID: "none", Input: map[string]any{"mails": []any{}}, Expected: map[string]any{"all": []any{}}},
	)

	report := l.wait(l.start(testset.RunRequest{}).ID)

	got := l.results(report.ID)
	require.Empty(t, got[0].Error)
	assert.Len(t, got[0].Checks[0].Actual, 3)
	assert.EqualValues(t, 3, l.calls.Load())
	assert.Empty(t, got[1].Error)
}

func TestSpendingLimits(t *testing.T) {
	tests := map[string]struct {
		limit                 workflow.SpendLimitConfig
		status                testset.RunStatus
		passed, errors, spent int // spent in thousandths of a dollar
	}{
		"for each run, applies to each example": {limit: workflow.SpendLimitConfig{RunUSD: number(0.001)}, status: testset.RunFinished, passed: 4, spent: 4},
		"for the day, ends the run":             {limit: workflow.SpendLimitConfig{DayUSD: number(0.002)}, status: testset.RunFailed, passed: 2, spent: 2},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			schema := sortMail()
			schema.SpendLimit = &tt.limit
			l.save(schema)
			l.set(stepSet(), message("1", "a", "sales"), message("2", "b", "sales"), message("3", "c", "sales"), message("4", "d", "sales"))

			report := l.wait(l.start(testset.RunRequest{Concurrency: 1}).ID)

			assert.Equal(t, tt.status, report.Status)
			assert.Equal(t, tt.passed, report.Report.Passed)
			assert.Equal(t, tt.errors, report.Report.Errors, "an example without money is not a wrong answer")
			if tt.status == testset.RunFailed {
				assert.Contains(t, report.Error, "AI spending limit reached")
			}
			totals, err := l.spending.Totals("", "sort-mail", time.Now())
			require.NoError(t, err)
			assert.Equal(t, spend.FromFloat(float64(tt.spent)/1000), totals.SchemaDay)
		})
	}
}

func TestAnotherReplicaContinuesARun(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	l.hold = make(chan struct{})
	run := l.start(testset.RunRequest{Concurrency: 2})
	require.Eventually(t, func() bool { return l.calls.Load() == 2 }, 5*time.Second, time.Millisecond)

	other := l.replica()
	report, err := other.FindRun(context.Background(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, testset.RunRunning, report.Status)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 2, l.calls.Load(), "a run has one owner")

	require.NoError(t, l.service.Stop(context.Background()))
	report, err = other.FindRun(context.Background(), run.ID)
	require.NoError(t, err)
	assert.Zero(t, report.Report.Done, "an example cut short has no result")
	close(l.hold)
	l.service = other
	report = l.wait(run.ID)

	assert.Equal(t, testset.RunFinished, report.Status)
	assert.Equal(t, 4, report.Report.Done)
}

func TestStartResumesARunWithoutOwner(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	l.hold = make(chan struct{})
	run := l.start(testset.RunRequest{})
	require.NoError(t, l.service.Stop(context.Background()))
	close(l.hold)

	l.replica().Start()

	assert.Eventually(t, func() bool {
		saved, err := l.params.Store.FindRun(run.ID)
		return err == nil && saved.Status == testset.RunFinished
	}, 5*time.Second, 5*time.Millisecond)
}

func TestCancelRun(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	l.hold = make(chan struct{})
	defer close(l.hold)
	run := l.start(testset.RunRequest{Concurrency: 1})

	report, err := l.service.CancelRun(context.Background(), run.ID)

	require.NoError(t, err)
	assert.Equal(t, testset.RunCancelled, report.Status)
	assert.NotNil(t, report.FinishedAt)
	assert.Eventually(t, func() bool { return l.busy.running.Load() == 0 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, testset.RunCancelled, l.wait(run.ID).Status)
}

func TestRunKeepsTheWorkflowItStartedWith(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), message("a", "my invoice", "billing"))
	changed := sortMail()
	changed.Edges[0].Input[2].Value = careful
	l.save(changed)

	old := l.wait(l.start(testset.RunRequest{Version: 1}).ID)
	active := l.wait(l.start(testset.RunRequest{}).ID)

	assert.Equal(t, 0, old.Report.Passed)
	assert.Equal(t, 1, active.Report.Passed)
	assert.Equal(t, 2, active.SchemaVersion)
}

func TestMistakesAreFoundBeforeTheRun(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	runs := map[string]struct {
		req  testset.RunRequest
		want string
	}{
		"unknown step":     {testset.RunRequest{Overrides: []testset.Override{{Step: "x", Input: "model", Value: "m"}}}, `no step "x"`},
		"unknown input":    {testset.RunRequest{Overrides: []testset.Override{{Step: "sort", Input: "promt", Value: "m"}}}, `no input "promt"`},
		"wrong type":       {testset.RunRequest{Overrides: []testset.Override{{Step: "sort", Input: "model", Value: 3.0}}}, "expected string"},
		"no value":         {testset.RunRequest{Overrides: []testset.Override{{Step: "sort", Input: "model"}}}, "value is required"},
		"trigger":          {testset.RunRequest{Overrides: []testset.Override{{Step: "start", Input: "x", Value: 1.0}}}, "input"},
		"too many at once": {testset.RunRequest{Concurrency: 21}, "concurrency"},
	}
	for name, tt := range runs {
		t.Run(name, func(t *testing.T) {
			_, err := l.service.StartRun(context.Background(), "mail", tt.req)
			require.ErrorIs(t, err, testset.ErrInvalid)
			assert.ErrorContains(t, err, tt.want)
		})
	}
	_, err := l.service.StartRun(context.Background(), "mail", testset.RunRequest{Version: 9})
	require.ErrorIs(t, err, repositories.ErrSchemaVersionNotFound)

	sets := map[string]struct {
		change func(s *testset.TestSet)
		want   string
	}{
		"step with effects":           {func(s *testset.TestSet) { s.Step = "send" }, "a test does not call"},
		"unknown step":                {func(s *testset.TestSet) { s.Step = "nope" }, `no step "nope"`},
		"unknown mock":                {func(s *testset.TestSet) { s.Mocks = testset.Mocks{"nope": {}} }, `mock for step "nope"`},
		"no checks":                   {func(s *testset.TestSet) { s.Checks = nil }, "checks"},
		"bad id":                      {func(s *testset.TestSet) { s.ID = "../x" }, "id"},
		"unknown kind":                {func(s *testset.TestSet) { s.Checks[0].Kind = "judge" }, "kind"},
		"workflow field without step": {func(s *testset.TestSet) { s.Step, s.Checks[0].Field = "", "label" }, "step id"},
		"tolerance of a label":        {func(s *testset.TestSet) { s.Checks[0].Tolerance = 1 }, "tolerance"},
	}
	for name, tt := range sets {
		t.Run("set: "+name, func(t *testing.T) {
			s := stepSet()
			tt.change(&s)
			_, err := l.service.SaveSet(context.Background(), &s)
			require.ErrorIs(t, err, testset.ErrInvalid)
			assert.ErrorContains(t, err, tt.want)
		})
	}

	examples := map[string]testset.Example{
		"no expected":      {ID: "x"},
		"unknown check":    {ID: "x", Expected: map[string]any{"tem": "a"}},
		"label of objects": {ID: "x", Expected: map[string]any{"team": map[string]any{}}},
		"too large":        message("x", strings.Repeat("a", testset.MaxExampleBytes), "sales"),
	}
	for name, e := range examples {
		t.Run("example: "+name, func(t *testing.T) {
			_, err := l.service.SaveExamples(context.Background(), "mail", []testset.Example{e})
			assert.ErrorIs(t, err, testset.ErrInvalid)
		})
	}
	_, err = l.service.SaveExamples(context.Background(), "mail", []testset.Example{mails[0], mails[0]})
	assert.ErrorIs(t, err, testset.ErrInvalid)
	assert.Zero(t, l.calls.Load())
}

func TestExampleWithAWrongInputName(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(),
		testset.Example{ID: "typo", Input: map[string]any{"inptu": "hi"}, Expected: map[string]any{"team": "sales"}},
		testset.Example{ID: "type", Input: map[string]any{"input": "hi", "temperature": "hot"}, Expected: map[string]any{"team": "sales"}},
		testset.Example{ID: "missing", Expected: map[string]any{"team": "sales"}},
	)

	got := l.results(l.wait(l.start(testset.RunRequest{}).ID).ID)

	assert.Contains(t, got[0].Error, `no input "inptu"`)
	assert.Contains(t, got[1].Error, "temperature")
	assert.Contains(t, got[2].Error, `does not give the input "input"`)
	assert.Zero(t, l.calls.Load())
}

func TestDeleteSetRemovesItsContent(t *testing.T) {
	l := newLab(t)
	l.save(sortMail())
	l.set(stepSet(), mails...)
	run := l.wait(l.start(testset.RunRequest{}).ID)
	ref, err := l.params.Store.ListExamples("mail")
	require.NoError(t, err)
	key := "test-sets/mail/" + ref[0].Hash + ".json"
	exists, err := l.params.Objects.Exists(context.Background(), key)
	require.NoError(t, err)
	require.True(t, exists)

	require.NoError(t, l.service.DeleteSet(context.Background(), "mail"))

	exists, err = l.params.Objects.Exists(context.Background(), key)
	require.NoError(t, err)
	assert.False(t, exists)
	_, err = l.service.FindRun(context.Background(), run.ID)
	require.ErrorIs(t, err, testset.ErrNotFound)
	assert.ErrorIs(t, l.service.DeleteSet(context.Background(), "mail"), testset.ErrNotFound)
}

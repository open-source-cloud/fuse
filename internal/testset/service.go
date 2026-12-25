package testset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/uuid"
	"golang.org/x/sync/errgroup"
)

const (
	defaultConcurrency = 4
	maxConcurrency     = 20
	// blobRequests is how many objects are read or written at the same time.
	blobRequests = 16
)

// Service manages test sets and runs them.
type Service struct {
	store   Store
	objects objectstore.ObjectStore
	graphs  Graphs
	exec    *executor
	runner  *runner
}

// Params are what a Service needs.
type Params struct {
	Store    Store
	Objects  objectstore.ObjectStore
	Graphs   Graphs
	Packages packages.Registry
	Secrets  secrets.SecretStore
	// Environment resolves the secrets of a run that names none.
	Environment string
	Activity    Activity
}

// NewService creates a Service. Start makes it take over the runs another process left behind.
func NewService(p Params) *Service {
	s := &Service{
		store: p.Store, objects: p.Objects, graphs: p.Graphs,
		exec: &executor{packages: p.Packages, secrets: p.Secrets, environment: p.Environment},
	}
	s.runner = newRunner(s, p.Activity)
	return s
}

// Start resumes the runs without an owner, in the background.
func (s *Service) Start() { s.runner.start() }

// Stop interrupts the runs of this process, waits for them and leaves them for another one.
func (s *Service) Stop(ctx context.Context) error { return s.runner.stop(ctx) }

// SaveSet creates or replaces a test set, after checking it against the workflow.
func (s *Service) SaveSet(ctx context.Context, set *TestSet) (*TestSet, error) {
	if err := set.Validate(); err != nil {
		return nil, err
	}
	graph, err := s.graphs.FindByID(set.SchemaID)
	if err != nil {
		return nil, err
	}
	schema := graph.Schema()
	if err := (&plan{Schema: schema, Step: set.Step, Checks: set.Checks, Mocks: set.Mocks}).check(graph); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(set.Mocks)
	if err != nil {
		return nil, invalid("mocks: %s", err)
	}
	if len(raw) > MaxExampleBytes {
		return nil, invalid("mocks are larger than %d bytes", MaxExampleBytes)
	}
	if set.MocksHash, err = s.putRaw(ctx, set.ID, raw); err != nil {
		return nil, err
	}
	set.UpdatedAt = now()
	if err := s.store.SaveSet(set); err != nil {
		return nil, err
	}
	return s.FindSet(ctx, set.ID)
}

// FindSet returns a test set with its mocks.
func (s *Service) FindSet(ctx context.Context, id string) (*TestSet, error) {
	set, err := s.store.FindSet(id)
	if err != nil {
		return nil, err
	}
	return set, s.get(ctx, id, set.MocksHash, &set.Mocks)
}

// ListSets returns every test set, without the mocks.
func (s *Service) ListSets() ([]*TestSet, error) { return s.store.ListSets() }

// DeleteSet deletes a test set with its examples, runs and stored content.
func (s *Service) DeleteSet(ctx context.Context, id string) error {
	if !idPattern.MatchString(id) {
		return ErrNotFound
	}
	runs, err := s.store.ListRuns(id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	for _, run := range runs {
		s.runner.interrupt(run.ID)
	}
	// The content goes also when the set is already gone, so a delete that failed halfway can be repeated.
	deleted := s.store.DeleteSet(id)
	if deleted != nil && !errors.Is(deleted, ErrNotFound) {
		return deleted
	}
	if err := s.objects.DeletePrefix(ctx, folder(id)); err != nil {
		return fmt.Errorf("delete the content of test set %s: %w", id, err)
	}
	return deleted
}

// SaveExamples adds examples, or replaces the ones with the same id, and returns their ids.
func (s *Service) SaveExamples(ctx context.Context, setID string, examples []Example) ([]string, error) {
	if len(examples) == 0 || len(examples) > MaxExamplesPerRequest {
		return nil, invalid("send 1 to %d examples at a time", MaxExamplesPerRequest)
	}
	set, err := s.store.FindSet(setID)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.ListExamples(setID)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(saved)+len(examples))
	for _, e := range saved {
		known[e.ID] = true
	}
	refs, raws, ids := make([]ExampleRef, len(examples)), make([][]byte, len(examples)), make([]string, len(examples))
	for i := range examples {
		if refs[i], raws[i], err = examples[i].prepare(set.Checks); err != nil {
			return nil, err
		}
		ids[i] = refs[i].ID
		if slices.Contains(ids[:i], ids[i]) {
			return nil, invalid("example %q is in the request twice", ids[i])
		}
		known[ids[i]] = true
	}
	if len(known) > MaxExamples {
		return nil, invalid("a test set can have %d examples", MaxExamples)
	}
	err = each(ctx, len(raws), func(ctx context.Context, i int) error {
		_, err := s.putRaw(ctx, setID, raws[i])
		return err
	})
	if err != nil {
		return nil, err
	}
	return ids, s.store.SaveExamples(setID, refs)
}

// Page is a part of a list.
type Page[T any] struct {
	Items []T `json:"items"`
	// Total is how many items there are in all pages.
	Total int `json:"total"`
}

// ListExamples returns examples in the order they were added.
func (s *Service) ListExamples(ctx context.Context, setID string, offset, limit int) (*Page[Example], error) {
	if _, err := s.store.FindSet(setID); err != nil {
		return nil, err
	}
	refs, err := s.store.ListExamples(setID)
	if err != nil {
		return nil, err
	}
	part := slicePage(refs, offset, limit)
	page := &Page[Example]{Items: make([]Example, len(part)), Total: len(refs)}
	err = each(ctx, len(part), func(ctx context.Context, i int) error {
		e, err := s.example(ctx, setID, part[i])
		if err == nil {
			page.Items[i] = *e
		}
		return err
	})
	return page, err
}

// DeleteExample removes an example from the set. Past runs keep their results.
func (s *Service) DeleteExample(setID, exampleID string) error {
	return s.store.DeleteExample(setID, exampleID)
}

// RunRequest says what to try in a run.
type RunRequest struct {
	// Name tells runs apart, such as "shorter prompt". Optional.
	Name string `json:"name,omitempty"`
	// Version is the version of the workflow to run. Zero is the active one.
	Version int `json:"version,omitempty"`
	// Overrides replace inputs of steps, such as the prompt or the model.
	Overrides []Override `json:"overrides,omitempty"`
	// Environment resolves the credentials. Empty is the default one of the engine.
	Environment string `json:"environment,omitempty"`
	// Concurrency is how many examples run at the same time, 1 to 20. Zero is 4.
	Concurrency int `json:"concurrency,omitempty"`
}

// StartRun creates a run with the examples the set has now and runs it in the background.
func (s *Service) StartRun(ctx context.Context, setID string, req RunRequest) (*Run, error) {
	set, err := s.FindSet(ctx, setID)
	if err != nil {
		return nil, err
	}
	p, version, err := s.newPlan(set, req)
	if err != nil {
		return nil, err
	}
	examples, err := s.store.ListExamples(setID)
	if err != nil {
		return nil, err
	}
	if len(examples) == 0 {
		return nil, invalid("the test set has no examples")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, invalid("overrides: %s", err)
	}
	run := &Run{
		ID: uuid.V7(), TestSetID: setID, Name: req.Name, Status: RunRunning, SchemaVersion: version, CreatedAt: now(),
	}
	if run.PlanHash, err = s.putRaw(ctx, setID, raw); err != nil {
		return nil, err
	}
	if err := s.store.CreateRun(run, examples); err != nil {
		return nil, err
	}
	return run, s.runner.take(run.ID)
}

func (s *Service) newPlan(set *TestSet, req RunRequest) (*plan, int, error) {
	if len(req.Name) > maxNameLength {
		return nil, 0, invalid("name is longer than %d bytes", maxNameLength)
	}
	if req.Concurrency == 0 {
		req.Concurrency = defaultConcurrency
	}
	if req.Concurrency < 1 || req.Concurrency > maxConcurrency {
		return nil, 0, invalid("concurrency must be 1 to %d", maxConcurrency)
	}
	version := req.Version
	if version == 0 {
		history, err := s.graphs.GetVersionHistory(set.SchemaID)
		if err != nil {
			return nil, 0, err
		}
		version = history.ActiveVersion
	}
	graph, err := s.graphs.FindByIDAndVersion(set.SchemaID, version)
	if err != nil {
		return nil, 0, err
	}
	original := graph.Schema()
	p := &plan{
		Schema: original.Clone(), Step: set.Step, Checks: set.Checks, Mocks: set.Mocks,
		Overrides: req.Overrides, Environment: req.Environment, Concurrency: req.Concurrency,
	}
	if err := p.check(graph); err != nil {
		return nil, 0, err
	}
	for _, o := range req.Overrides {
		if err := override(&p.Schema, graph, o); err != nil {
			return nil, 0, err
		}
	}
	if len(req.Overrides) > 0 {
		if err := p.Schema.CheckStaticInputs(); err != nil {
			return nil, 0, invalid("overrides: %s", err)
		}
	}
	if _, err := s.exec.build(&p.Schema); err != nil {
		return nil, 0, invalid("the workflow cannot run: %s", err)
	}
	return p, version, nil
}

// ListRuns returns the runs of a test set, newest first.
func (s *Service) ListRuns(setID string) ([]*Run, error) {
	if _, err := s.store.FindSet(setID); err != nil {
		return nil, err
	}
	return s.store.ListRuns(setID)
}

// FindRun returns a run and its score so far.
func (s *Service) FindRun(ctx context.Context, runID string) (*RunReport, error) {
	report, _, err := s.report(ctx, runID)
	return report, err
}

func (s *Service) report(ctx context.Context, runID string) (*RunReport, []*Result, error) {
	run, err := s.store.FindRun(runID)
	if err != nil {
		return nil, nil, err
	}
	if run.Status == RunRunning {
		// Its process may be gone. Whoever looks at the run gets it going again.
		if err := s.runner.take(runID); err != nil {
			return nil, nil, err
		}
	}
	p, err := s.plan(ctx, run)
	if err != nil {
		return nil, nil, err
	}
	results, err := s.store.ListResults(runID)
	if err != nil {
		return nil, nil, err
	}
	return &RunReport{Run: *run, Overrides: p.Overrides, Environment: p.Environment, Report: newReport(p.Checks, results)}, results, nil
}

// ExampleResult is what one example gave in a run.
type ExampleResult struct {
	ExampleID string       `json:"exampleId"`
	Status    ResultStatus `json:"status"`
	// Error says why the example gave no answer.
	Error  string        `json:"error,omitempty"`
	Checks []CheckResult `json:"checks,omitempty"`
	// NotRun are the steps with effects where the workflow stopped.
	NotRun           []string `json:"notRun,omitempty"`
	PromptTokens     int      `json:"promptTokens"`
	CompletionTokens int      `json:"completionTokens"`
	CostUSD          *float64 `json:"costUsd,omitempty"`
	DurationMs       int64    `json:"durationMs"`
}

// CheckResult sets the answer of an example beside the expected one.
type CheckResult struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	Expected any    `json:"expected"`
	Actual   any    `json:"actual"`
}

// ListResults returns the outcome of each example, all of them or the ones with a status.
func (s *Service) ListResults(ctx context.Context, runID string, status ResultStatus, offset, limit int) (*Page[ExampleResult], error) {
	run, err := s.store.FindRun(runID)
	if err != nil {
		return nil, err
	}
	results, err := s.store.ListResults(runID)
	if err != nil {
		return nil, err
	}
	if status != "" {
		if !slices.Contains([]ResultStatus{ResultPending, ResultPassed, ResultFailed, ResultError}, status) {
			return nil, invalid("status must be pending, passed, failed or error")
		}
		results = slices.DeleteFunc(results, func(r *Result) bool { return r.Status != status })
	}
	part := slicePage(results, offset, limit)
	page := &Page[ExampleResult]{Items: make([]ExampleResult, len(part)), Total: len(results)}
	err = each(ctx, len(part), func(ctx context.Context, i int) error {
		var err error
		page.Items[i], err = s.exampleResult(ctx, run.TestSetID, part[i])
		return err
	})
	return page, err
}

func (s *Service) exampleResult(ctx context.Context, setID string, r *Result) (ExampleResult, error) {
	out := ExampleResult{
		ExampleID: r.Example.ID, Status: r.Status, Error: r.Error,
		PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, DurationMs: r.Duration.Milliseconds(),
	}
	if r.CostNanoUSD != nil {
		dollars := float64(*r.CostNanoUSD) / 1e9
		out.CostUSD = &dollars
	}
	if r.Status == ResultPending {
		return out, nil
	}
	var info detail
	if err := s.get(ctx, setID, r.DetailHash, &info); err != nil {
		return out, err
	}
	e, err := s.example(ctx, setID, r.Example)
	if err != nil {
		return out, err
	}
	out.NotRun = info.NotRun
	for _, score := range r.Scores {
		out.Checks = append(out.Checks, CheckResult{
			Name: score.Check, Passed: score.Passed, Expected: e.Expected[score.Check], Actual: info.Actual[score.Check],
		})
	}
	return out, nil
}

// CancelRun stops a run. The examples already tried keep their results.
func (s *Service) CancelRun(ctx context.Context, runID string) (*RunReport, error) {
	if _, err := s.store.FindRun(runID); err != nil {
		return nil, err
	}
	if _, err := s.store.CancelRun(runID, now()); err != nil {
		return nil, err
	}
	// Another process finds out at its next heartbeat.
	s.runner.interrupt(runID)
	return s.FindRun(ctx, runID)
}

// Compare scores two runs on the examples both of them tried, so the numbers can be set side by side.
func (s *Service) Compare(ctx context.Context, baseID, candidateID string) (*Comparison, error) {
	base, baseResults, err := s.report(ctx, baseID)
	if err != nil {
		return nil, err
	}
	candidate, candidateResults, err := s.report(ctx, candidateID)
	if err != nil {
		return nil, err
	}
	if base.TestSetID != candidate.TestSetID {
		return nil, invalid("the runs are of different test sets")
	}
	basePlan, err := s.plan(ctx, &base.Run)
	if err != nil {
		return nil, err
	}
	candidatePlan, err := s.plan(ctx, &candidate.Run)
	if err != nil {
		return nil, err
	}
	a, b, leftOut := inBoth(baseResults, candidateResults)
	base.Report, candidate.Report = newReport(basePlan.Checks, a), newReport(candidatePlan.Checks, b)
	c := &Comparison{
		Base: *base, Candidate: *candidate, Compared: len(a), LeftOut: leftOut, Fixed: []string{}, Broken: []string{},
		ChecksChanged: !slices.Equal(basePlan.Checks, candidatePlan.Checks),
	}
	for i := range a {
		switch before, after := a[i].Status == ResultPassed, b[i].Status == ResultPassed; {
		case after && !before:
			c.Fixed = append(c.Fixed, b[i].Example.ID)
		case before && !after:
			c.Broken = append(c.Broken, b[i].Example.ID)
		}
	}
	return c, nil
}

// now has the precision both databases keep.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func folder(setID string) string { return "test-sets/" + setID + "/" }

func (s *Service) putRaw(ctx context.Context, setID string, raw []byte) (string, error) {
	hash := hashOf(raw)
	if err := s.objects.Put(ctx, folder(setID)+hash+".json", raw); err != nil {
		return "", fmt.Errorf("store the content of test set %s: %w", setID, err)
	}
	return hash, nil
}

func (s *Service) get(ctx context.Context, setID, hash string, into any) error {
	raw, err := s.objects.Get(ctx, folder(setID)+hash+".json")
	if err != nil {
		return fmt.Errorf("read the content of test set %s: %w", setID, err)
	}
	return json.Unmarshal(raw, into)
}

func (s *Service) example(ctx context.Context, setID string, ref ExampleRef) (*Example, error) {
	var c content
	if err := s.get(ctx, setID, ref.Hash, &c); err != nil {
		return nil, err
	}
	return &Example{ID: ref.ID, Input: c.Input, Expected: c.Expected, Mocks: c.Mocks}, nil
}

func (s *Service) plan(ctx context.Context, run *Run) (*plan, error) {
	p := &plan{}
	return p, s.get(ctx, run.TestSetID, run.PlanHash, p)
}

func slicePage[T any](all []T, offset, limit int) []T {
	start := min(max(offset, 0), len(all))
	return all[start:min(start+max(limit, 0), len(all))]
}

// each calls do for 0 to n-1, some at the same time, and returns the first error.
func each(ctx context.Context, n int, do func(ctx context.Context, i int) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(blobRequests)
	for i := range n {
		g.Go(func() error { return do(ctx, i) })
	}
	return g.Wait()
}

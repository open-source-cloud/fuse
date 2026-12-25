package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ErrReplayInvalid is wrapped by every error that says why an execution cannot be replayed the way
// it was asked.
var ErrReplayInvalid = errors.New("cannot replay")

func replayError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrReplayInvalid, fmt.Sprintf(format, args...))
}

const (
	forEachFunctionID = "system/foreach"
	// replayUntilStart marks, in the data of a replay:result entry, a result that is only used
	// until a start step starts: the step is on a cycle and runs again after it.
	replayUntilStart = "untilStart"
)

type (
	// ReplayOptions says where a replay starts and what it changes.
	ReplayOptions struct {
		// FromNode is the step to start from. Empty starts from the trigger.
		FromNode string
		// FromFailed starts from every step that failed or never ended, instead of FromNode.
		FromFailed bool
		// Input replaces fields of the input of the step the replay starts from.
		Input map[string]any
		// KeepResults are steps after the start whose saved results are used again.
		KeepResults []string
	}

	// ReplayPlan is what a replay will do. It is made before anything is stored.
	ReplayPlan struct {
		// Start are the steps that run first.
		Start []string
		// Reused are the steps that end at once with their saved result.
		Reused []string
		// Run are the steps that can run again, with their effects. Which of them do depends on
		// the conditions of the workflow.
		Run []string
		// Entries start the journal of the new execution.
		Entries []JournalEntry
	}

	savedResult struct {
		result     *workflow.FunctionResult
		untilStart bool
	}

	// replayState is what a replay took from the execution it replays. Nil for other executions.
	replayState struct {
		results map[string]savedResult
		// inputs has every start step that did not start yet, with the fields to replace.
		inputs map[string]map[string]any
	}

	// replaySource is what the journal of an execution says about its steps.
	replaySource struct {
		input map[string]any
		// hasInput is false when the execution ended before it could save its input.
		hasInput bool
		// saved has the final result of the last run of each step. A step that did not end has none.
		saved map[string]*workflow.FunctionResult
		// before is saved as it was when the last run of the start step began.
		before map[string]*workflow.FunctionResult
		// started has every step that ran outside a loop.
		started map[string]bool
		// loopOutputs has the last result of each step inside a loop.
		loopOutputs map[string]*workflow.FunctionResult
		// order has the steps of started, the first to start first.
		order  []string
		undone *undoneSteps
	}
)

// PlanReplay works out how to run an ended execution again on graph, from its journal. The graph
// can be another version of the workflow than the one that ran, and needs its node metadata.
func PlanReplay(graph *Graph, journal []JournalEntry, opts ReplayOptions) (*ReplayPlan, error) {
	if err := CheckReplayOptions(graph, opts); err != nil {
		return nil, err
	}
	source := readReplaySource(journal, opts.FromNode)
	if !source.hasInput {
		return nil, replayError("the execution ended before it started, so there is nothing to run again")
	}
	starts, err := source.startNodes(graph, opts)
	if err != nil {
		return nil, err
	}

	downstream := graph.reachableFrom(starts)
	results := source.reusable(graph, starts, downstream, opts)
	for _, nodeID := range opts.KeepResults {
		result := source.saved[nodeID]
		if source.undone.nodes[nodeID] {
			return nil, replayError("step %q was undone, so its result cannot be kept", nodeID)
		}
		if !graph.canReuse(nodeID, result) {
			return nil, replayError("step %q has no saved result to keep", nodeID)
		}
		results[nodeID] = savedResult{result: result}
	}

	input, override := source.input, opts.Input
	if starts[0] == graph.Trigger().ID() {
		input, override = mergedInput(source.input, opts.Input), nil
	}

	plan := &ReplayPlan{Start: starts}
	for {
		plan.Entries = replayEntries(graph, input, starts, override, results)
		plan.Entries = numbered(append(plan.Entries, source.loopEntries(graph, results)...))
		reused, first, err := simulateReplay(graph, plan.Entries)
		if err != nil {
			return nil, err
		}
		if err := source.checkReplayStarts(starts, first); err != nil {
			return nil, err
		}
		plan.Reused = reused
		plan.Run = stepsToRun(graph, first, results)
		// Other steps can run too, for example a new one on a parallel branch. What comes after
		// them has to run as well.
		if !dropOutdated(graph, first, results, opts.KeepResults) {
			return plan, nil
		}
	}
}

// numbered gives the entries of a new journal their sequence and time.
func numbered(entries []JournalEntry) []JournalEntry {
	journal := NewJournal()
	for _, entry := range entries {
		journal.Append(entry)
	}
	return journal.Entries()
}

// stepsToRun returns the steps that can run once the first ones do.
func stepsToRun(graph *Graph, first []string, results map[string]savedResult) []string {
	after := graph.reachableFrom(first)
	var steps []string
	for _, node := range graph.schema.Nodes {
		saved, reused := results[node.ID]
		if (after[node.ID] || slices.Contains(first, node.ID)) && (!reused || saved.untilStart) {
			steps = append(steps, node.ID)
		}
	}
	return steps
}

// dropOutdated forgets the results of steps that come after one that runs, and reports whether
// there were any.
func dropOutdated(graph *Graph, first []string, results map[string]savedResult, keep []string) bool {
	before := len(results)
	after := graph.reachableFrom(first)
	maps.DeleteFunc(results, func(nodeID string, saved savedResult) bool {
		return after[nodeID] && !saved.untilStart && !slices.Contains(keep, nodeID)
	})
	return len(results) < before
}

// CheckReplayOptions refuses options that cannot work for any execution on graph.
func CheckReplayOptions(graph *Graph, opts ReplayOptions) error {
	loopSteps := graph.loopSteps()
	if opts.FromFailed && opts.FromNode != "" {
		return replayError("choose a step to start from or the failed ones, not both")
	}
	if opts.FromFailed && len(opts.Input) > 0 {
		return replayError("the input can only be changed when the replay starts from one step")
	}
	for _, nodeID := range append([]string{opts.FromNode}, opts.KeepResults...) {
		if nodeID == "" {
			continue
		}
		if _, err := graph.FindNode(nodeID); err != nil {
			return replayError("this version of the workflow has no step %q", nodeID)
		}
		if loopID := loopSteps[nodeID]; loopID != "" {
			return replayError("step %q runs inside the loop %q, use the loop itself", nodeID, loopID)
		}
	}
	if slices.Contains(opts.KeepResults, graph.replayStart(opts.FromNode)) && !opts.FromFailed {
		return replayError("the replay starts from step %q, so its result cannot be kept", graph.replayStart(opts.FromNode))
	}
	if opts.FromNode == "" || opts.FromNode == graph.Trigger().ID() {
		return nil
	}
	return checkStepInput(graph, opts.FromNode, opts.Input)
}

// replayStart returns the step a replay starts from: the trigger when none was chosen.
func (g *Graph) replayStart(nodeID string) string {
	if nodeID == "" {
		return g.trigger.ID()
	}
	return nodeID
}

// checkStepInput refuses fields the function of the step does not take.
func checkStepInput(graph *Graph, nodeID string, input map[string]any) error {
	node, err := graph.FindNode(nodeID)
	if err != nil {
		return err
	}
	metadata := node.FunctionMetadata()
	if metadata == nil {
		return nil
	}
	for name, value := range input {
		param, known := metadata.Input.Parameters[name]
		if !known && !metadata.Input.CustomParameters {
			return replayError("step %q has no input %q", nodeID, name)
		}
		if !known || value == nil {
			continue
		}
		if err := ValidateInputMapping(&param, value); err != nil {
			return replayError("input %q of step %q: %s", name, nodeID, err)
		}
	}
	return nil
}

func readReplaySource(journal []JournalEntry, fromNode string) *replaySource {
	s := &replaySource{
		saved:       map[string]*workflow.FunctionResult{},
		started:     map[string]bool{},
		loopOutputs: map[string]*workflow.FunctionResult{},
		undone:      newUndoneSteps(),
	}
	loops := iterationThreads{}
	for i := range journal {
		entry := &journal[i]
		onIteration := loops.track(*entry)
		s.undone.read(entry)
		if onIteration {
			if entry.Type == JournalStepCompleted && entry.Result != nil && !isAccepted(entry.Result) {
				s.loopOutputs[entry.FunctionNodeID] = entry.Result
			}
			continue
		}
		s.read(entry, fromNode)
	}
	s.undone.forget(s)
	return s
}

func (s *replaySource) read(entry *JournalEntry, fromNode string) {
	switch entry.Type {
	case JournalReplayInput:
		s.input, s.hasInput = entry.Input, true
	case JournalStateChanged:
		if entry.State == StateUntriggered { // it was accepted, and may have ended before it started
			s.input, s.hasInput = entry.Input, true
		}
	case JournalStepStarted:
		if len(s.started) == 0 {
			s.input, s.hasInput = entry.Input, true // the first step is the trigger
		}
		if entry.FunctionNodeID == fromNode {
			s.before = maps.Clone(s.saved)
		}
		if !s.started[entry.FunctionNodeID] {
			s.started[entry.FunctionNodeID] = true
			s.order = append(s.order, entry.FunctionNodeID)
		}
		delete(s.saved, entry.FunctionNodeID)
	case JournalStepRetrying:
		delete(s.saved, entry.FunctionNodeID)
	case JournalStepCompleted, JournalStepFailed:
		if entry.Result != nil && !isAccepted(entry.Result) {
			s.saved[entry.FunctionNodeID] = entry.Result
			s.undone.execs[entry.Result] = entry.ExecID
		}
	}
}

// isAccepted reports whether an async function only said that its result comes later.
func isAccepted(result *workflow.FunctionResult) bool {
	return result.Async && result.Output.Status == workflow.FunctionSuccess && result.Output.Data == nil
}

func (s *replaySource) startNodes(graph *Graph, opts ReplayOptions) ([]string, error) {
	if len(s.started) == 0 || !opts.FromFailed {
		return []string{graph.replayStart(opts.FromNode)}, nil
	}
	var starts []string
	for _, node := range graph.schema.Nodes {
		if s.started[node.ID] && !graph.canReuse(node.ID, s.saved[node.ID]) {
			starts = append(starts, node.ID)
		}
	}
	if len(starts) == 0 {
		return nil, replayError("no step of the execution failed or was left unfinished")
	}
	return s.undone.withoutLater(graph, s.order, starts), nil
}

// reusable returns the results to use again: those of steps that do not come after a start step,
// and, for steps on a cycle with it, the result they had when it started.
func (s *replaySource) reusable(graph *Graph, starts []string, downstream map[string]bool, opts ReplayOptions) map[string]savedResult {
	results := map[string]savedResult{}
	before := s.before
	if opts.FromFailed {
		before = s.saved
	}
	for _, node := range graph.schema.Nodes {
		result := s.saved[node.ID]
		if downstream[node.ID] {
			result = before[node.ID]
		}
		if slices.Contains(starts, node.ID) || !graph.canReuse(node.ID, result) {
			continue
		}
		results[node.ID] = savedResult{result: result, untilStart: downstream[node.ID]}
	}
	return results
}

// loopEntries returns the last outputs of the steps inside reused loops, which steps after the loop
// may read.
func (s *replaySource) loopEntries(graph *Graph, results map[string]savedResult) []JournalEntry {
	loopSteps := graph.loopSteps()
	var entries []JournalEntry
	for _, node := range graph.schema.Nodes {
		output, ran := s.loopOutputs[node.ID]
		if _, reused := results[loopSteps[node.ID]]; ran && reused {
			entries = append(entries, JournalEntry{Type: JournalReplayResult, FunctionNodeID: node.ID, Result: output})
		}
	}
	return entries
}

func mergedInput(input, changes map[string]any) map[string]any {
	if len(changes) == 0 {
		return input
	}
	merged := make(map[string]any, len(input)+len(changes))
	maps.Copy(merged, input)
	maps.Copy(merged, changes)
	return merged
}

func replayEntries(graph *Graph, input map[string]any, starts []string, override map[string]any, results map[string]savedResult) []JournalEntry {
	entries := make([]JournalEntry, 0, 1+len(starts)+len(results))
	entries = append(entries, JournalEntry{Type: JournalReplayInput, Input: input})
	for _, nodeID := range starts {
		entries = append(entries, JournalEntry{Type: JournalReplayStart, FunctionNodeID: nodeID, Input: override})
	}
	for _, node := range graph.schema.Nodes {
		saved, ok := results[node.ID]
		if !ok {
			continue
		}
		entry := JournalEntry{Type: JournalReplayResult, FunctionNodeID: node.ID, Result: saved.result}
		if saved.untilStart {
			entry.Data = map[string]any{replayUntilStart: true}
		}
		entries = append(entries, entry)
	}
	return entries
}

// checkReplayStarts makes sure the saved results lead to every start step and to nothing before it.
// They do not when the workflow took another path, or when the new version has new steps on the way.
func (s *replaySource) checkReplayStarts(starts, first []string) error {
	for _, nodeID := range starts {
		if slices.Contains(first, nodeID) {
			continue
		}
		if len(first) == 0 {
			return replayError("the saved results do not lead to step %q", nodeID)
		}
		reason := "has no saved result"
		if slices.ContainsFunc(first, func(id string) bool { return s.undone.nodes[id] }) {
			reason = "was undone"
		}
		return replayError("step %q would only run after %s, which %s: start from there",
			nodeID, strings.Join(first, ", "), reason)
	}
	return nil
}

// planResolver stands in for secrets while a replay is planned, which runs no step.
type planResolver struct{}

func (planResolver) Resolve(context.Context, string, string) (secrets.SecretValue, error) {
	return secrets.NewSecretValue(""), nil
}

// simulateReplay follows the saved results through the graph and returns the steps that reuse one,
// in order, and the first steps that have to run.
func simulateReplay(graph *Graph, entries []JournalEntry) (reused, first []string, err error) {
	wf := New("replay-plan", graph, "")
	wf.SetSecretResolver(planResolver{})
	wf.Journal().LoadFrom(slices.Clone(entries))

	pending := []workflowactions.Action{wf.Start()}
	for limit := 100 + 100*len(graph.schema.Nodes); len(pending) > 0; limit-- {
		if limit == 0 {
			return nil, nil, replayError("the saved results go around a cycle that does not end")
		}
		var step *workflowactions.RunFunctionAction
		switch action := pending[0].(type) {
		case *workflowactions.RunFunctionAction:
			step = action
		case *workflowactions.RunParallelFunctionsAction:
			branches := make([]workflowactions.Action, 0, len(action.Actions)+len(pending))
			for _, branch := range action.Actions {
				branches = append(branches, branch)
			}
			pending = append(branches, pending[1:]...)
			continue
		default:
			pending = pending[1:]
			continue
		}
		pending = pending[1:]
		nodeID := wf.nodeOf(step.FunctionExecID)
		next, ok := wf.CompleteReused(step.FunctionExecID)
		if !ok {
			first = append(first, nodeID)
			continue
		}
		reused = append(reused, nodeID)
		if next != nil {
			pending = append([]workflowactions.Action{next}, pending...)
		}
	}
	return reused, first, nil
}

func (w *Workflow) nodeOf(execID workflow.ExecID) string {
	entry, exists := w.auditLog.Get(execID.String())
	if !exists {
		return ""
	}
	return entry.FunctionNodeID
}

func (w *Workflow) loadReplayEntry(entry JournalEntry) {
	if w.replay == nil {
		w.replay = &replayState{results: map[string]savedResult{}, inputs: map[string]map[string]any{}}
	}
	switch entry.Type {
	case JournalReplayInput:
		w.triggerInput = entry.Input
	case JournalReplayStart:
		w.replay.inputs[entry.FunctionNodeID] = entry.Input
	case JournalReplayResult:
		if entry.Result == nil {
			return
		}
		if w.graph.loopSteps()[entry.FunctionNodeID] != "" {
			w.aggregatedOutput.Set(entry.FunctionNodeID, entry.Result.Output.Data)
			return
		}
		untilStart, _ := entry.Data[replayUntilStart].(bool)
		w.replay.results[entry.FunctionNodeID] = savedResult{result: entry.Result, untilStart: untilStart}
	}
}

// startStep notes that a step starts and returns its input with the fields a replay replaces, and
// what is still wrong with it. Nothing is wrong for a step that does not run.
func (r *replayState) startStep(nodeID string, input map[string]any, inputErr error) (map[string]any, error) {
	if r == nil {
		return input, inputErr
	}
	changes, isStart := r.inputs[nodeID]
	if !isStart {
		if _, reused := r.results[nodeID]; reused {
			return input, nil
		}
		return input, inputErr
	}
	delete(r.inputs, nodeID)
	maps.DeleteFunc(r.results, func(_ string, saved savedResult) bool { return saved.untilStart })
	return mergedInput(input, changes), withoutInputs(inputErr, changes)
}

// CompleteReused ends a step of a replay with the result saved by the execution it replays, so its
// function does not run, and returns what comes next: nil when the workflow fails there. ok is
// false for a step that has to run.
func (w *Workflow) CompleteReused(execID workflow.ExecID) (next workflowactions.Action, ok bool) {
	if w.replay == nil {
		return nil, false
	}
	entry, exists := w.auditLog.Get(execID.String())
	if !exists {
		return nil, false
	}
	t := w.threads.Get(entry.ThreadID)
	saved, found := w.replay.results[entry.FunctionNodeID]
	if !found || t == nil || t.isIteration() {
		return nil, false
	}
	w.setResult(execID, saved.result, map[string]any{journalReused: true})
	if saved.result.Output.Status == workflow.FunctionSuccess {
		return w.Next(entry.ThreadID), true
	}
	node, err := w.graph.FindNode(entry.FunctionNodeID)
	if err != nil {
		return nil, true
	}
	return w.followErrorEdge(t, node), true
}

// canReuse reports whether a saved result can stand for a run of the step. A failure can only when
// the workflow handles it.
func (g *Graph) canReuse(nodeID string, result *workflow.FunctionResult) bool {
	node, err := g.FindNode(nodeID)
	if err != nil || result == nil {
		return false
	}
	if result.Output.Status == workflow.FunctionSuccess {
		return true
	}
	return slices.ContainsFunc(node.OutputEdges(), func(edge *Edge) bool { return edge.schema.OnError })
}

// reachableFrom returns the steps that can run after any of the given ones. A given step is only
// among them when it is on a cycle or after another one.
func (g *Graph) reachableFrom(nodeIDs []string) map[string]bool {
	reached := map[string]bool{}
	pending := slices.Clone(nodeIDs)
	for len(pending) > 0 {
		node, err := g.FindNode(pending[0])
		pending = pending[1:]
		if err != nil {
			continue
		}
		for _, edge := range node.OutputEdges() {
			if to := edge.To().ID(); !reached[to] {
				reached[to] = true
				pending = append(pending, to)
			}
		}
	}
	return reached
}

// loopSteps returns the steps inside foreach loops, each with the ID of its loop.
func (g *Graph) loopSteps() map[string]string {
	steps := map[string]string{}
	for _, node := range g.schema.Nodes {
		if node.Function != forEachFunctionID {
			continue
		}
		loop := g.nodes[node.ID]
		each := findNamedOutputEdge(loop, "each")
		if each == nil {
			continue
		}
		body := g.reachableFrom([]string{each.To().ID()})
		body[each.To().ID()] = true
		delete(body, node.ID)
		for nodeID := range body {
			if _, nested := steps[nodeID]; !nested {
				steps[nodeID] = node.ID
			}
		}
	}
	return steps
}

package testset

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/spend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/store"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// exampleTimeout bounds one example, unless the workflow has its own total timeout.
	exampleTimeout = 10 * time.Minute
	// maxSteps stops a workflow whose steps go in a circle.
	maxSteps = 1000
)

// errSpendLimit stops a run: the examples left would all fail for the same reason, which says nothing
// about the answers.
var errSpendLimit = errors.New("the AI spending limit was reached before the end")

// Graphs reads workflow schemas.
type Graphs interface {
	FindByID(schemaID string) (*internalworkflow.Graph, error)
	FindByIDAndVersion(schemaID string, version int) (*internalworkflow.Graph, error)
	GetVersionHistory(schemaID string) (*internalworkflow.SchemaVersionHistory, error)
}

// executor runs one example in this process, driving the same state machine the engine uses. It has no
// way to reach the actors, the triggers or the store of executions.
type executor struct {
	packages packages.Registry
	secrets  secrets.SecretStore
	// environment resolves secrets when the run names none.
	environment string
}

// build returns a graph with the metadata of its functions.
func (x *executor) build(schema *internalworkflow.GraphSchema) (*internalworkflow.Graph, error) {
	graph, err := internalworkflow.NewGraph(schema)
	if err != nil {
		return nil, err
	}
	for _, node := range schema.Nodes {
		pkg, err := x.packageOf(node.Function)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", node.ID, err)
		}
		metadata, err := pkg.GetFunctionMetadata(node.Function)
		if err != nil {
			return nil, fmt.Errorf("step %q: function %q: %w", node.ID, node.Function, err)
		}
		if err := graph.UpdateNodeMetadata(node.ID, metadata); err != nil {
			return nil, err
		}
	}
	return graph, nil
}

func (x *executor) packageOf(functionID string) (*packages.LoadedPackage, error) {
	slash := strings.LastIndex(functionID, "/")
	if slash < 0 {
		return nil, fmt.Errorf("function %q: %w", functionID, internalworkflow.ErrInvalidFunctionFormat)
	}
	pkg, err := x.packages.Get(functionID[:slash])
	if err != nil {
		return nil, fmt.Errorf("function %q: %w", functionID, err)
	}
	return pkg, nil
}

// detail is what is stored about an example besides its scores.
type detail struct {
	// Actual has the answer of each check.
	Actual map[string]any `json:"actual"`
	// NotRun are the steps with effects that the example reached. The workflow stopped there.
	NotRun []string `json:"notRun,omitempty"`
}

// run executes an example and scores it. The error is not about the example: it stops the whole run.
func (x *executor) run(ctx context.Context, p *plan, base *internalworkflow.Graph, e *Example) (*Result, *detail, error) {
	started := time.Now()
	timeout := exampleTimeout
	if t := p.Schema.Timeout; t != nil && t.Total > 0 {
		timeout = t.Total.Duration()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ctx, receipt := llm.WithReceipt(ctx)

	result, info := &Result{}, &detail{Actual: map[string]any{}}
	ex, err := x.start(ctx, p, base, e)
	if err == nil {
		err = ex.drive()
		info.NotRun = ex.notRun
		result.PromptTokens, result.CompletionTokens = ex.promptTokens, ex.completionTokens
	}
	if bill := receipt.Take(); bill.CostReported {
		cost := int64(spend.FromFloat(bill.CostUSD))
		result.CostNanoUSD = &cost
	}
	if err != nil && reachedSharedLimit(err) {
		return nil, nil, fmt.Errorf("%w: %s", errSpendLimit, err)
	}
	if err == nil {
		err = ex.answers(p, e, info.Actual)
	}
	result.Duration = time.Since(started)
	if err != nil {
		result.Status, result.Error = ResultError, err.Error()
	}
	result.Scores = scoreAll(p.Checks, e.Expected, info.Actual, err == nil)
	if err == nil {
		result.Status = ResultPassed
		if slices.ContainsFunc(result.Scores, func(s Score) bool { return !s.Passed }) {
			result.Status = ResultFailed
		}
	}
	return result, info, nil
}

func scoreAll(checks []Check, expected, actual map[string]any, answered bool) []Score {
	scores := make([]Score, 0, len(checks))
	for _, c := range checks {
		want, ok := expected[c.Name]
		if !ok {
			continue
		}
		if answered {
			scores = append(scores, c.score(want, actual[c.Name]))
		} else {
			scores = append(scores, c.missing(want))
		}
	}
	return scores
}

// reachedSharedLimit tells a limit per day or month, which stops every example, from a limit per run,
// which applies to each example alone. Functions report errors as text, so the text is all there is.
func reachedSharedLimit(err error) bool {
	_, after, found := strings.Cut(err.Error(), spend.ErrLimitReached.Error()+": ")
	return found && !strings.HasPrefix(after, "this run")
}

// execution is one example in progress. Only the goroutine of drive changes it.
type execution struct {
	*executor
	ctx      context.Context
	workflow *internalworkflow.Workflow
	mocks    Mocks

	finished chan stepDone
	running  int
	steps    int
	loops    map[string]*internalworkflow.ForEachState // by exec id of the foreach step
	loopOf   map[uint16]string                         // exec id of the foreach step, by thread of an iteration
	notRun   []string

	promptTokens, completionTokens int
}

type stepDone struct {
	action *workflowactions.RunFunctionAction
	output workflow.FunctionOutput
}

func (x *executor) start(ctx context.Context, p *plan, base *internalworkflow.Graph, e *Example) (*execution, error) {
	schema, input, err := p.forExample(base, e.Input)
	if err != nil {
		return nil, err
	}
	graph, err := x.build(schema)
	if err != nil {
		return nil, err
	}
	environment := p.Environment
	if environment == "" {
		environment = x.environment
	}
	id := workflow.NewID()
	wf := internalworkflow.New(id, graph, environment)
	wf.SetTriggerInput(input)
	wf.SetSecretResolver(secrets.NewResolver(x.secrets, environment))
	return &execution{
		executor: x,
		ctx:      spend.WithRun(ctx, spend.NewTestRun(schema.ID, spend.LimitsFrom(schema.SpendLimit))),
		workflow: wf,
		mocks:    p.mocksFor(e),
		finished: make(chan stepDone),
		loops:    map[string]*internalworkflow.ForEachState{},
		loopOf:   map[uint16]string{},
	}, nil
}

// drive runs the workflow until no step is left to run or one fails.
func (e *execution) drive() error {
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.ctx = ctx
	if err := e.act(e.workflow.Trigger()); err != nil {
		return err
	}
	for e.running > 0 {
		select {
		case done := <-e.finished:
			e.running--
			if err := e.complete(done); err != nil {
				return err
			}
		case <-ctx.Done():
			return e.timedOut()
		}
	}
	return nil
}

func (e *execution) timedOut() error {
	if errors.Is(e.ctx.Err(), context.DeadlineExceeded) {
		return errors.New("the example took too long")
	}
	return e.ctx.Err()
}

func (e *execution) act(action workflowactions.Action) error {
	switch a := action.(type) {
	case *workflowactions.NoopAction:
		return nil
	case *workflowactions.RunFunctionAction:
		return e.step(a, 0)
	case *workflowactions.RunParallelFunctionsAction:
		for _, one := range a.Actions {
			if err := e.step(one, 0); err != nil {
				return err
			}
		}
		return nil
	case *workflowactions.RetryFunctionAction:
		return e.step(&a.RunFunctionAction, a.Delay)
	case *workflowactions.FailAction:
		return errors.New(a.Reason)
	default:
		return fmt.Errorf("a test cannot run the action %s", action.Type())
	}
}

// step runs a step, answers for it, or leaves it out.
func (e *execution) step(action *workflowactions.RunFunctionAction, delay time.Duration) error {
	if e.steps++; e.steps > maxSteps {
		return fmt.Errorf("the workflow ran more than %d steps", maxSteps)
	}
	entry, ok := e.workflow.AuditLog().Get(action.FunctionExecID.String())
	if !ok {
		return fmt.Errorf("step of %s not found", action.FunctionID)
	}
	node, err := e.workflow.Graph().FindNode(entry.FunctionNodeID)
	if err != nil {
		return err
	}
	if output, mocked := e.mocks[node.ID()]; mocked {
		output = maps.Clone(output)
		if output == nil {
			output = map[string]any{}
		}
		if action.FunctionID == system.ForEachFullFunctionID {
			output["_foreach_phase"] = "done"
		}
		e.answer(action, workflow.NewFunctionSuccessOutput(output))
		return nil
	}
	if message := e.workflow.InputError(action.FunctionExecID); message != "" {
		e.answer(action, failure(errors.New(message)))
		return nil
	}
	switch {
	case action.FunctionID == system.ForEachFullFunctionID:
		return e.startLoop(action, node.ID())
	case action.FunctionID == system.SleepFullFunctionID:
		e.answer(action, workflow.NewFunctionSuccessOutput(map[string]any{"sleptFor": "completed"}))
	case !isSafe(action.FunctionID), writesFile(action.FunctionID, action.Args):
		// The branch ends here. What the checks read may already be there.
		if !slices.Contains(e.notRun, node.ID()) {
			e.notRun = append(e.notRun, node.ID())
		}
	default:
		if action.FunctionID == agentFunction {
			if err := checkAgent(action.Args); err != nil {
				return fmt.Errorf("step %q: %w", node.ID(), err)
			}
		}
		e.call(action, node.Schema().Timeout, delay)
	}
	return nil
}

func (e *execution) answer(action *workflowactions.RunFunctionAction, output workflow.FunctionOutput) {
	e.background(action, func(context.Context) workflow.FunctionOutput { return output })
}

// call runs the function of a step.
func (e *execution) call(action *workflowactions.RunFunctionAction, timeout *internalworkflow.TimeoutConfig, delay time.Duration) {
	e.background(action, func(ctx context.Context) workflow.FunctionOutput {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return failure(ctx.Err())
		}
		if timeout != nil && timeout.Execution > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout.Execution.Duration())
			defer cancel()
		}
		output, err := e.invoke(ctx, action)
		if errors.Is(err, context.DeadlineExceeded) {
			return failure(errors.New("the step took too long"))
		}
		if err != nil {
			return failure(err)
		}
		return output
	})
}

func (e *execution) invoke(ctx context.Context, action *workflowactions.RunFunctionAction) (workflow.FunctionOutput, error) {
	pkg, err := e.packageOf(action.FunctionID)
	if err != nil {
		return workflow.FunctionOutput{}, err
	}
	input, err := workflow.NewFunctionInputWith(action.Args)
	if err != nil {
		return workflow.FunctionOutput{}, err
	}
	if action.FunctionID == agentFunction {
		ctx = agents.WithStore(ctx, agents.NewMemoryStore())
	}
	info := workflow.NewExecutionInfo(e.workflow.ID(), action.FunctionExecID, e.workflow.Environment(), input).WithContext(ctx)
	return pkg.ExecuteFunctionAndWait(ctx, action.FunctionID, info)
}

func (e *execution) background(action *workflowactions.RunFunctionAction, run func(context.Context) workflow.FunctionOutput) {
	e.running++
	ctx := e.ctx
	go func() {
		output := run(ctx)
		select {
		case e.finished <- stepDone{action: action, output: output}:
		case <-ctx.Done():
		}
	}()
}

func failure(err error) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()})
}

// complete records the output of a step and moves its thread on.
func (e *execution) complete(done stepDone) error {
	e.addUsage(done.output.Data["usage"])
	threadID, execID := done.action.ThreadID, done.action.FunctionExecID
	e.workflow.SetResultFor(execID, &workflow.FunctionResult{Output: done.output})
	if done.output.Status != workflow.FunctionSuccess {
		if message := errors.New(fmt.Sprint(done.output.Data["error"])); reachedSharedLimit(message) {
			return message
		}
		action := e.workflow.HandleNodeFailure(threadID, execID)
		if action == nil {
			return e.failed(done)
		}
		return e.act(action)
	}
	return e.advance(threadID)
}

func (e *execution) failed(done stepDone) error {
	entry, _ := e.workflow.AuditLog().Get(done.action.FunctionExecID.String())
	return fmt.Errorf("step %q failed: %v", entry.FunctionNodeID, done.output.Data["error"])
}

func (e *execution) addUsage(usage any) {
	counts, ok := usage.(map[string]any)
	if !ok {
		return
	}
	if n, ok := numberOf(counts["promptTokens"]); ok {
		e.promptTokens += int(n)
	}
	if n, ok := numberOf(counts["completionTokens"]); ok {
		e.completionTokens += int(n)
	}
}

func (e *execution) advance(threadID uint16) error {
	action := e.workflow.Next(threadID)
	if action.Type() != workflowactions.ActionNoop {
		return e.act(action)
	}
	return e.endIteration(threadID)
}

func (e *execution) startLoop(action *workflowactions.RunFunctionAction, nodeID string) error {
	items, _ := action.Args["items"].([]any)
	if len(items) == 0 {
		e.workflow.CompleteForEach(action.FunctionExecID, nil)
		return e.advance(action.ThreadID)
	}
	state := internalworkflow.NewForEachState(action.FunctionExecID, action.ThreadID, nodeID, items,
		intOf(action.Args["batchSize"]), intOf(action.Args["concurrency"]))
	e.loops[action.FunctionExecID.String()] = state
	for _, i := range state.FirstBatches() {
		if err := e.startIteration(state, i); err != nil {
			return err
		}
	}
	return nil
}

func intOf(v any) int {
	n, _ := numberOf(v)
	return int(n)
}

func (e *execution) startIteration(state *internalworkflow.ForEachState, index int) error {
	batch := state.GetBatch(index)
	input := map[string]any{"index": index, "total": len(state.Items), "isLast": index == state.TotalBatches-1}
	if state.BatchSize == 1 {
		input["item"] = batch[0]
	} else {
		input["batch"] = batch
	}
	action, threadID, err := e.workflow.StartForEachIteration(state.ExecID, index, state.NodeID, input)
	if err != nil {
		return err
	}
	state.StartBatch(threadID, index)
	e.loopOf[threadID] = state.ExecID.String()
	return e.act(action)
}

// endIteration goes on with the loop when the thread that ended was one of its iterations.
func (e *execution) endIteration(threadID uint16) error {
	loop, ok := e.loopOf[threadID]
	if !ok {
		return nil
	}
	delete(e.loopOf, threadID)
	state := e.loops[loop]
	next, done := state.RecordCompletion(threadID, e.workflow.EndForEachIteration(threadID))
	if done {
		delete(e.loops, loop)
		e.workflow.CompleteForEach(state.ExecID, state.Results)
		return e.advance(state.ThreadID)
	}
	if next >= 0 {
		return e.startIteration(state, next)
	}
	return nil
}

// answers reads what the checks compare. A step that ran more than once gives its last output.
func (e *execution) answers(p *plan, example *Example, into map[string]any) error {
	outputs := e.workflow.AggregatedOutputSnapshot()
	for _, c := range p.Checks {
		if _, scored := example.Expected[c.Name]; !scored {
			continue
		}
		stepID, path := c.locate(p.Step)
		output, ran := outputs[stepID]
		if !ran {
			if len(e.notRun) > 0 {
				return fmt.Errorf("step %q did not run: the workflow stopped at %q, which tests do not call. Add its output to mocks", stepID, e.notRun)
			}
			return fmt.Errorf("step %q did not run", stepID)
		}
		value, err := plain(output)
		if err != nil {
			return fmt.Errorf("read the output of step %q: %w", stepID, err)
		}
		fields, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("step %q has no output", stepID)
		}
		kv, err := store.NewWith(fields)
		if err != nil {
			return err
		}
		into[c.Name] = kv.Get(path)
	}
	return nil
}

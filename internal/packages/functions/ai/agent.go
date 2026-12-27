package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/adk/v2/platform"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AgentFunctionID is the id of the agent function.
const AgentFunctionID = "agent"

const (
	// defaultMaxIterations is the default reasoning-loop bound.
	defaultMaxIterations = 10
	// maxMaxIterations is the hard upper bound an author may request.
	maxMaxIterations = 100
	// defaultAgentTimeout bounds the working time of a run when the node sets no timeout.
	defaultAgentTimeout = 5 * time.Minute
	// maxAgentTimeout is the longest working time an author may request.
	maxAgentTimeout = 30 * 24 * time.Hour
	// maxArgumentRepairs bounds how often one turn is asked again for unreadable tool arguments.
	maxArgumentRepairs = 2
	// agentName names the agent inside adk-go; it is not shown to the model.
	agentName = "fuse_agent"
)

// errMaxIterations is returned when the model still wants to call tools at the iteration limit.
var errMaxIterations = errors.New("max iterations reached")

// errOutOfTime is returned when a run used up its working time.
var errOutOfTime = errors.New("time limit reached")

// ErrAgentInputRequired is returned when the required task input is missing.
var ErrAgentInputRequired = errors.New("ai/agent: input is required")

// AgentFunctionMetadata returns the metadata for the agent function.
func AgentFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{Name: "input", Type: "string", Required: true, Description: "The task / goal the agent should accomplish"},
				{Name: "provider", Type: "string", Required: false, Description: "Provider registry key (e.g. openai, ollama). Defaults to the configured default provider"},
				{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
				{Name: "systemPrompt", Type: "string", Required: false, Description: "Optional system instruction prepended to the conversation"},
				{Name: "temperature", Type: "float", Required: false, Description: "Sampling temperature; if omitted the provider default is used"},
				{Name: "maxIterations", Type: "int", Required: false, Default: defaultMaxIterations, Description: "Maximum reasoning iterations over the whole run, restarts included (clamped to [1, 100])"},
				{Name: "timeout", Type: "string", Required: false, Default: defaultAgentTimeout.String(), Description: "Working time the whole run may take, restarts included, as a duration such as 90s, 30m or 12h (max 720h)"},
				{Name: "allowedTools", Type: "array", Required: false, Description: "Optional allowlist of full function ids the agent may use as tools; empty means all eligible built-in tools; functions of imported (rest) packages, of fuse/pkg/data and slow tools such as system/sleep are offered only when listed here; credential references are not resolved in tool arguments the model writes"},
				{Name: "toolSearch", Type: "bool", Required: false, Description: "Optional. The model gets one tool that finds the others, and reads a function only after it found it. For agents with many tools: with allowedTools it finds those, and without a list every function that can be a tool, also the imported and the slow ones. The tools of toolBindings, mcpServers, agents and workflows are always shown (ADR-0115)"},
				{Name: "maxContextTokens", Type: "int", Required: false, Description: "Optional token budget for the running transcript (approximate); 0/absent disables trimming (ADR-0028)"},
				{Name: "conversation", Type: "string", Required: false, Description: "Optional id of the conversation this message belongs to, usually mapped from the trigger. The agent then remembers the earlier messages with the same id in this workflow and environment, within maxContextTokens (32000 when absent). Empty means no memory"},
				{Name: "memory", Type: "string", Required: false, Description: "Optional id of the person or thing the agent remembers across conversations, such as a customer id, usually mapped from the trigger. Questions and answers are kept, the ones that fit the message are given to the model, and it can search for more. Whoever chooses the id can read the memory through the agent, so take it from a source you trust (ADR-0074)"},
				{Name: "contextStrategy", Type: "string", Validations: []string{"in=drop-oldest,summarize"}, Required: false, Description: "When over maxContextTokens: 'drop-oldest' (default) or 'summarize' (an extra LLM call summarizes dropped turns)"},
				{Name: "mcpServers", Type: "array", Required: false, Description: "Optional MCP servers whose tools the agent may use: a list of {name, credential, tools, timeout}. credential is the id of a credential with url and token fields (the model never sees them); tools is an optional allowlist of tool names (empty offers all, up to 64); timeout is in seconds (default 30, max 300). Tools are offered as mcp__<name>__<tool>"},
				{Name: "toolBindings", Type: "array", Required: false, Description: "Optional functions offered as tools with some inputs fixed by the node: a list of {function, bind, name, description}. bind maps input names to values, usually credential references such as {{credential:reporting.dsn}}; bound inputs are hidden from the model and filled in by the engine. Lets an agent use functions that take a credential, such as fuse/pkg/sql/query with dsn bound. name and description are what the model reads, so one function, such as system/subworkflow, can be offered several times. Offered even when allowedTools does not list them"},
				{Name: "accounts", Type: "array", Required: false, Description: "Optional accounts whose functions the agent may use: a list of {name, package, bind, functions, description}. package is one such as fuse/pkg/email or a group such as fuse/pkg/resend, and bind maps its inputs to values, usually credential references such as {{credential:mail.password}}. The model sees neither these inputs nor any other that decides where the credential is sent. functions, such as [\"emails/send\"], keeps only some. Tools are offered as <name>_<function>, and with toolSearch the model has to find them (ADR-0116)"},
				{Name: "confirm", Type: "bool", Required: false, Description: "Optional. The agent asks a person before every call that sends, writes, deletes or spends something outside the engine, also in a workflow it wrote. It stops until the answer, up to 24h. GET /v1/workflows/{id}/awakeables shows the question, and POST /v1/awakeables/{id}/resolve answers it with {\"data\": {\"approved\": true}} (ADR-0116)"},
				{Name: "agents", Type: "array", Required: false, Description: "Optional other agents this one may ask: a list of {schemaId, name, description}. Each is a workflow that takes message and contextId from its trigger and hands them to its own ai/agent node. name and description are what the model reads. The two agents share a conversation as long as this one's (ADR-0073)"},
				{Name: "workflows", Type: "map", Required: false, Description: "Optional. Lets the agent write workflows of its own, run them, read their runs and correct them: an object {timeout, maxRuns, turnOn}, which may be empty. timeout is the longest a run of such a workflow may take (default 10m, max 720h), maxRuns how many it may start in one run of the agent (default 20, max 200). Such a workflow can use only what the agent has as a tool, through allowedTools and toolBindings, and functions that choose, repeat, wait or compute. It starts by itself only with turnOn, an object {approval, minInterval, webhookToken}: the agent asks for a schedule or a webhook and the people in approval.approvers decide. approval takes the inputs of fuse/pkg/approval/request, such as approvers, language and emailFrom, minInterval is the shortest time between two starts of a schedule (default 1h), and webhookToken is a reference to the token callers of a webhook send, instead of an API key (ADR-0112)"},
				{Name: "outputSchema", Type: "array", Required: false, Description: "Optional list of {name,type,required,description} fields, which may be nested (docs/AI-DATA.md); when set the final output is a validated object matching this schema (ADR-0030)"},
			},
			Edges: workflow.InputEdgeMetadata{
				Count:      0,
				Parameters: make([]workflow.ParameterSchema, 0),
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "output", Type: "string", Required: true, Description: "The agent's final text answer"},
				{Name: "usage", Type: "map", Required: false, Description: "Aggregated token usage across all reasoning steps"},
				{Name: "steps", Type: "array", Required: false, Description: "Trace of each tool call: tool, arguments, and result or error"},
			},
			Edges: make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// makeAgentFunction builds the ai/agent function, closing over the provider
// registry, the tool registry, and the usage recorder (ADR-0029).
func makeAgentFunction(providers llm.Registry, tools ToolRegistry, usage UsageRecorder, opts Options) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input

		userInput := input.GetStr("input")
		if userInput == "" {
			return workflow.NewFunctionResultError(ErrAgentInputRequired)
		}

		providerName := input.GetStr("provider")

		mcpServers, err := parseMCPServers(input)
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}
		bindings, err := parseToolBindings(input)
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}
		accounts, err := parseAccounts(input)
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}
		peers, err := parsePeerAgents(input)
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}
		writes, err := parseWorkflowsConfig(input)
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}
		timeout, err := parseAgentTimeout(input.GetStr("timeout"))
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/agent: %w", err))
		}

		trace := &agentTrace{steps: make([]map[string]any, 0)}
		executor := &agentExecutor{
			tools:            tools,
			systemPrompt:     input.GetStr("systemPrompt"),
			temp:             optionalTemperature(input),
			maxIters:         clampIterations(input.GetInt("maxIterations")),
			wfID:             execInfo.WorkflowID,
			execID:           execInfo.ExecID,
			environment:      execInfo.Environment,
			nodeCtx:          execInfo.Context(),
			maxContextTokens: input.GetInt("maxContextTokens"),
			contextStrategy:  contextStrategyOrDefault(input.GetStr("contextStrategy")),
			outputSchema:     parseOutputSchema(input),
			mcpServers:       mcpServers,
			bindings:         bindings,
			accounts:         accounts,
			peers:            peers,
			mcp:              opts.MCP,
			refs:             opts.Refs,
			trace:            trace,
		}
		allowed, modelName := allowedToolSet(input), input.GetStr("model")
		executor.search, _ = input.Get("toolSearch").(bool)
		executor.confirm, _ = input.Get("confirm").(bool)
		conversationID, memoryID := input.GetStr("conversation"), input.GetStr("memory")
		if writes != nil {
			executor.workflows = &workflowWriter{
				store: opts.Workflows, config: *writes, schemaID: execInfo.SchemaID, runID: execInfo.WorkflowID.String(),
				environment: execInfo.Environment, prefix: ownerPrefix(execInfo.Environment, execInfo.SchemaID, memoryID, conversationID),
			}
		}

		// Provider resolution and the reasoning loop run in their own goroutine and report back
		// via Finish so the WorkflowFunc pool worker is freed immediately (mirrors ai/chat).
		// Resolution is here too because per-context provider keys (ADR-0031) may hit the secret
		// store. The model is opened ONCE and reused across the loop (stable within a run).
		transport.Go(execInfo, func() {
			output, err := func() (any, error) {
				opts := opts
				opts.Agents = agents.StoreFrom(execInfo.Context(), opts.Agents)
				run, err := openRun(execInfo.Context(), opts.Agents, execInfo)
				if err != nil {
					return nil, err
				}
				executor.saved = run
				executor.chat, err = openConversation(execInfo.Context(), opts, run, execInfo, conversationID, userInput, executor.maxContextTokens)
				if err != nil {
					return nil, err
				}
				known := executor.chat.reads(systemInstruction(executor.systemPrompt), userTurn(userInput))
				executor.memory, err = openMemory(execInfo.Context(), opts.Agents, execInfo, memoryID, userInput, known)
				if err != nil {
					return nil, err
				}
				executor.addMemoryTool()
				if executor.search {
					executor.hideFunctions(searchableTools(tools.ListTools(), allowed))
				} else {
					executor.addFunctionTools(tools.ListTools(), allowed)
				}

				ctx, cancel := context.WithTimeout(execInfo.Context(), timeout-run.worked)
				defer cancel()
				executor.model, err = openModel(ctx, providers, usage, AgentFunctionID, execInfo.Environment, providerName, modelName)
				if err != nil {
					return nil, fmt.Errorf("provider resolution failed: %w", err)
				}
				executor.model.total = run.used
				executor.model.onUsage = func(u llm.Usage) { run.addUsage(ctx, u) }

				output, err := executor.run(ctx, userInput)
				if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
					err = fmt.Errorf("%w after %s of work: %w", errOutOfTime, timeout, err)
				}
				return output, err
			}()
			if errors.Is(err, agents.ErrConflict) {
				// The executor that took over finishes the node; an answer from here would race it.
				log.Warn().Err(err).Str("workflowID", execInfo.WorkflowID.String()).Str("execID", execInfo.ExecID.String()).
					Msg("ai/agent: stopped, because another executor continues this run")
				return
			}
			if errors.Is(err, errWaiting) {
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionWaiting, nil))
				return
			}
			if err != nil {
				log.Error().Err(err).Str("provider", providerName).Msg("ai/agent failed")
				execInfo.Finish(errorOutput(fmt.Sprintf("ai/agent: %v", err)))
				return
			}
			if err := executor.memory.finish(execInfo.Context(), executor.saved); err != nil {
				log.Error().Err(err).Str("workflowID", execInfo.WorkflowID.String()).Msg("ai/agent: could not remember the answer")
			}
			if err := executor.chat.finish(execInfo.Context()); err != nil {
				// The answer is still worth giving, but the next message will not know about this one.
				log.Error().Err(err).Str("workflowID", execInfo.WorkflowID.String()).Msg("ai/agent: could not add the answer to its conversation")
			}
			execInfo.Finish(workflow.NewFunctionSuccessOutput(map[string]any{
				"output": output,
				"usage":  usageMap(executor.model.usage()),
				"steps":  trace.steps,
			}))
		})

		return workflow.NewFunctionResultAsync(), nil
	}
}

// agentExecutor holds the parameters and the state of one agent run. adk-go runs the reasoning loop
// (ADR-0047); the executor supplies the tools, the context policy and the shape of the output.
type agentExecutor struct {
	model        *meteredModel
	tools        ToolRegistry
	offered      []*agentTool
	systemPrompt string
	temp         *float32
	maxIters     int
	wfID         workflow.ID
	execID       workflow.ExecID
	environment  string
	nodeCtx      context.Context // node span context, passed on to tool calls
	outputSchema []field
	mcpServers   []mcpServerConfig
	mcp          MCPClient
	refs         RefResolver
	bindings     []toolBinding
	accounts     []agentAccount
	search       bool                 // the model finds its tools
	confirm      bool                 // a person is asked before a call that acts
	peers        []peerAgent          // other agents this one may ask
	bound        map[string]boundTool // tool name -> bound inputs
	trace        *agentTrace
	saved        *agentRun
	chat         *agentConversation // nil without a conversation
	memory       *agentMemory       // nil without a memory
	workflows    *workflowWriter    // nil when the agent may not write workflows

	maxContextTokens int
	contextStrategy  string
	droppedTurns     int              // turns left out so far, counted after the task
	summary          string           // summary of the dropped turns, with the summarize strategy
	conversation     []*genai.Content // turns of the latest model call, after trimming
}

// run loads the tools, drives the reasoning loop and returns the node's output: the answer or, with
// an outputSchema, the validated object.
func (e *agentExecutor) run(ctx context.Context, task string) (any, error) {
	if err := e.loadBoundTools(ctx); err != nil {
		return nil, err
	}
	if err := e.loadAccounts(ctx); err != nil {
		return nil, err
	}
	if e.search {
		e.addToolSearch()
	}
	if err := e.addWorkflowTools(ctx); err != nil {
		return nil, err
	}
	if err := e.loadMCPTools(ctx); err != nil {
		return nil, err
	}
	if err := e.addPeerAgents(); err != nil {
		return nil, err
	}
	e.askFirst()
	answer, err := e.reason(ctx, task)
	if err != nil {
		return nil, err
	}
	if len(e.outputSchema) == 0 {
		return contentText(answer), nil
	}

	// Structured output (ADR-0030): coerce the final answer into the requested schema.
	contents := e.conversation
	if contentText(answer) != "" {
		contents = append(slices.Clone(contents), answer)
	}
	obj, err := runStructured(ctx, e.model, structuredCall{
		Function: AgentFunctionID,
		System:   e.systemPrompt,
		Contents: appendTurn(contents, fmt.Sprintf("Give your final answer by calling the %q tool.", respondToolName)),
		Schema:   e.outputSchema,
	})
	if err != nil {
		return nil, fmt.Errorf("structured output failed: %w", err)
	}
	return obj, nil
}

// reason runs the adk-go agent until its final answer, an error or the iteration limit. A run an
// earlier process started goes on from its last stored turn.
func (e *agentExecutor) reason(ctx context.Context, task string) (*genai.Content, error) {
	history, err := e.saved.history(ctx)
	if err != nil {
		return nil, err
	}
	history.trace(e.trace, e.toolID)
	if history.answer != nil {
		e.conversation = e.chat.before(systemInstruction(e.systemPrompt), history.contents[:len(history.contents)-1])
		return history.answer, nil
	}
	if history.turns >= e.maxIters {
		return nil, errMaxIterations
	}
	var message *genai.Content // none: adk-go goes on from the stored session
	switch {
	case len(history.contents) == 0:
		message = genai.NewContentFromText(task, genai.RoleUser)
	case len(history.pending) > 0:
		if message, err = e.answerPending(ctx, history); err != nil {
			return nil, err
		}
	}
	e.saved.beginTurn(history.turns)

	offered := make([]tool.Tool, 0, len(e.offered))
	for _, t := range e.offered {
		offered = append(offered, t)
	}
	worker, err := llmagent.New(llmagent.Config{
		Name:                  agentName,
		Model:                 agentModel{e.model, e.chat},
		GenerateContentConfig: &genai.GenerateContentConfig{Temperature: e.temp},
		Tools:                 offered,
		BeforeModelCallbacks:  []llmagent.BeforeModelCallback{e.beginTurn, e.setSystemPrompt, e.hideTools, e.applyContextPolicy},
		OnToolErrorCallbacks:  []llmagent.OnToolErrorCallback{e.onToolError},
	})
	if err != nil {
		return nil, fmt.Errorf("build agent: %w", err)
	}
	r, err := runner.New(runner.Config{
		AppName:        e.saved.session.App,
		Agent:          worker,
		SessionService: e.saved.sessions,
	})
	if err != nil {
		return nil, fmt.Errorf("build agent runner: %w", err)
	}

	// Tools of one turn run in the order the model asked for them, since they may depend on each
	// other's effects.
	ctx = platform.WithTaskRunner(ctx, runInOrder)
	for {
		answer, err := e.converse(ctx, r, message)
		if err != nil || answer != nil {
			return answer, err
		}
		// adk-go stops after every turn that calls a slow tool, also when the call failed at once.
		if message = nil; e.saved.turn >= e.maxIters {
			return nil, errMaxIterations
		}
	}
}

// converse runs model turns until the final answer. It returns errWaiting when slow calls are open,
// and no answer when adk-go stopped after a turn whose calls all have one.
func (e *agentExecutor) converse(ctx context.Context, r *runner.Runner, message *genai.Content) (*genai.Content, error) {
	var answer *genai.Content
	called := false
	limits := agent.RunConfig{MaxLLMCalls: e.maxIters - e.saved.turn}
	if e.chat.watched() {
		limits.StreamingMode = agent.StreamingModeSSE
	}
	for event, err := range r.Run(ctx, e.saved.session.User, e.saved.session.ID, message, limits) {
		if errors.Is(err, errTurnRefused) {
			break
		}
		if errors.Is(err, agent.ErrLLMCallsLimitExceeded) {
			return nil, errMaxIterations
		}
		if err != nil {
			return nil, fmt.Errorf("completion failed: %w", err)
		}
		if event.Partial { // agentModel showed it; the whole turn follows
			continue
		}
		e.chat.changed()
		if event.Content != nil && len(functionCalls(event.Content)) > 0 {
			called, answer = true, nil
			continue
		}
		if event.IsFinalResponse() {
			answer = event.Content
		}
	}
	// adk-go runs the turns in a goroutine of its own, so what they changed is read only after the end.
	switch {
	case e.saved.failure != nil:
		return nil, e.saved.failure
	case len(e.saved.open) > 0:
		return nil, errWaiting
	case answer == nil && !called:
		return nil, fmt.Errorf("completion failed: %w", errNoResponse)
	default:
		return answer, nil
	}
}

// runInOrder is an adk-go task runner without parallelism.
func runInOrder(ctx context.Context, tasks []func(context.Context)) {
	for _, task := range tasks {
		task(ctx)
	}
}

// agentModel asks again when the model writes tool arguments that are not JSON. adk-go fails the
// whole run on them, but small models make this mistake and recover once told.
type agentModel struct {
	*meteredModel
	chat *agentConversation // gets the text of a streamed turn while it is written
}

// GenerateContent runs one model turn, repeating it up to maxArgumentRepairs times.
func (m agentModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		for attempt := 0; ; attempt++ {
			var badArguments error
			var draft strings.Builder
			for resp, err := range m.meteredModel.GenerateContent(ctx, req, stream) {
				if errors.Is(err, openaimodel.ErrFunctionCallArgs) && attempt < maxArgumentRepairs {
					badArguments = err
					break
				}
				if err == nil && resp.Partial {
					if text := contentText(resp.Content); text != "" {
						draft.WriteString(text)
						m.chat.draft(draft.String())
					}
				}
				if !yield(resp, err) {
					return
				}
			}
			if badArguments == nil {
				return
			}
			retry := *req
			retry.Contents = appendTurn(req.Contents, fmt.Sprintf("Your last tool call was not run: %v. Call the tool again with arguments that are a valid JSON object.", badArguments))
			req = &retry
		}
	}
}

// beginTurn numbers the model turn that starts. It refuses one while calls of the turn before are open,
// since the model would go on without their answers, and one of a run whose state cannot be saved.
func (e *agentExecutor) beginTurn(agent.Context, *model.LLMRequest) (*model.LLMResponse, error) {
	if e.saved.failure != nil || len(e.saved.open) > 0 {
		return nil, errTurnRefused
	}
	e.saved.beginTurn(e.saved.turn + 1)
	return nil, nil
}

// setSystemPrompt sends the node's system prompt exactly as written. adk-go's own instruction would
// add a sentence with the agent's name and expand {placeholders} the author did not mean as such.
func (e *agentExecutor) setSystemPrompt(_ agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
	config := genai.GenerateContentConfig{}
	if req.Config != nil {
		config = *req.Config
	}
	config.SystemInstruction = systemInstruction(e.systemPrompt)
	req.Config = &config
	return nil, nil
}

// applyContextPolicy bounds the conversation to maxContextTokens (ADR-0028) before each model call.
// adk-go keeps the whole session and builds the request from it every time, so the policy only
// changes what this call sends.
func (e *agentExecutor) applyContextPolicy(ctx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
	start := trimStart(systemInstruction(e.systemPrompt), req.Contents, e.memory.budget(e.maxContextTokens))
	if dropped := start - headTurns; dropped > e.droppedTurns {
		newlyDropped := req.Contents[headTurns+e.droppedTurns : start]
		step := map[string]any{"context": "trimmed", "strategy": e.contextStrategy, "droppedTurns": len(newlyDropped)}
		if e.contextStrategy == contextStrategySummarize && e.summarize(ctx, newlyDropped) {
			step["summarized"] = true
		}
		e.droppedTurns = dropped
		e.trace.add(step)
	}
	if e.droppedTurns > 0 {
		req.Contents = append([]*genai.Content{e.taskTurn(req.Contents[0])}, req.Contents[headTurns+e.droppedTurns:]...)
	}
	req.Contents = e.chat.before(systemInstruction(e.systemPrompt), e.memory.before(req.Contents))
	e.conversation = req.Contents
	return nil, nil
}

// taskTurn returns the user's task with the summary of the dropped turns, if there is one. The summary
// holds tool results, so it goes in the user's turn and not in the system prompt.
func (e *agentExecutor) taskTurn(task *genai.Content) *genai.Content {
	if e.summary == "" {
		return task
	}
	return &genai.Content{Role: task.Role, Parts: append(slices.Clone(task.Parts), genai.NewPartFromText("Summary of earlier turns: "+e.summary))}
}

// summarize folds the newly dropped turns into the running summary. It reports false when the model
// call fails, and those turns are then dropped without a summary.
func (e *agentExecutor) summarize(ctx context.Context, dropped []*genai.Content) bool {
	var b strings.Builder
	if e.summary != "" {
		fmt.Fprintf(&b, "summary so far: %s\n", e.summary)
	}
	for _, c := range dropped {
		writeTurn(&b, c)
	}
	turn, err := e.model.complete(ctx, userTurn(b.String()), &genai.GenerateContentConfig{
		SystemInstruction: systemInstruction("Summarize the following conversation turns concisely, preserving facts, tool results, and decisions."),
	})
	if err != nil {
		log.Warn().Err(err).Msg("ai/agent context summarization failed; dropping oldest turns instead")
		return false
	}
	summary := contentText(turn)
	if summary == "" {
		return false
	}
	e.summary = summary
	return true
}

// writeTurn renders a turn as text for the summary prompt.
func writeTurn(b *strings.Builder, c *genai.Content) {
	for _, p := range c.Parts {
		switch {
		case p == nil || p.Thought:
		case p.FunctionCall != nil:
			args, _ := json.Marshal(p.FunctionCall.Args)
			fmt.Fprintf(b, "tool call %s: %s\n", p.FunctionCall.Name, args)
		case p.FunctionResponse != nil:
			result, _ := json.Marshal(p.FunctionResponse.Response)
			fmt.Fprintf(b, "tool result %s: %s\n", p.FunctionResponse.Name, result)
		case p.Text != "":
			fmt.Fprintf(b, "%s: %s\n", c.Role, p.Text)
		}
	}
}

// allowedToolSet reads the optional allowedTools input into a set of full
// function ids, or nil when unset (meaning all eligible tools except opt-in ones).
func allowedToolSet(input *workflow.FunctionInput) map[string]struct{} {
	raw := input.GetAnySliceOrDefault("allowedTools", nil)
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			set[s] = struct{}{}
		}
	}
	// A list without a valid id allows no tool. It must not fall back to every tool.
	return set
}

// parseAgentTimeout reads the timeout input.
func parseAgentTimeout(s string) (time.Duration, error) {
	if s == "" {
		return defaultAgentTimeout, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > maxAgentTimeout {
		return 0, fmt.Errorf("timeout must be a duration up to %s, such as 30m or 12h; got %q", maxAgentTimeout, s)
	}
	return d, nil
}

// clampIterations applies the default and the hard cap.
func clampIterations(v int) int {
	if v <= 0 {
		return defaultMaxIterations
	}
	if v > maxMaxIterations {
		return maxMaxIterations
	}
	return v
}

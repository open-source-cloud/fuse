package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowHandlerFactory redefines the WorkflowHandler factory generic type for better readability
type WorkflowHandlerFactory ActorFactory[*WorkflowHandler]

// NewWorkflowHandlerFactory DI method for creating the WorkflowHandler factory
func NewWorkflowHandlerFactory(
	cfg *config.Config,
	graphService services.GraphService,
	workflowRepository repositories.WorkflowRepository,
	journalRepository repositories.JournalRepository,
	awakeableRepository repositories.AwakeableRepository,
	traceRepo repositories.TraceRepository,
	eventBus events.EventBus,
	fuseMetrics *metrics.FuseMetrics,
	tracingProvider *tracing.Provider,
	secretStore secrets.SecretStore,
	claimRepo repositories.ClaimRepository,
	accepted *services.AcceptedWorkflows,
	tracker *activity.Tracker,
	approvalRepository repositories.ApprovalRepository,
	contracts *contract.Checker,
	waiting *runwait.Hub,
	slots repositories.SlotRepository,
	debounces repositories.DebounceRepository,
	signalStore repositories.SignalRepository,
	failureNotifier services.FailureNotifier,
	runEndNotifier services.RunEndNotifier,
	agentRepository repositories.AgentRepository,
	workerTasks *services.WorkerTaskService,
	agentWorkflows ai.WorkflowStore,
) *WorkflowHandlerFactory {
	startSlots := make(chan struct{}, maxConcurrentStarts)
	return &WorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowHandler{
				config:             cfg,
				graphService:       graphService,
				workflowRepository: workflowRepository,
				journalRepo:        journalRepository,
				awakeableRepo:      awakeableRepository,
				traceRepo:          traceRepo,
				eventBus:           eventBus,
				fuseMetrics:        fuseMetrics,
				tracingProvider:    tracingProvider,
				secretStore:        secretStore,
				claimRepo:          claimRepo,
				accepted:           accepted,
				tracker:            tracker,
				approvalRepo:       approvalRepository,
				contracts:          contracts,
				waiting:            waiting,
				startSlots:         startSlots,
				slots:              slots,
				debounces:          debounces,
				signalStore:        signalStore,
				failureNotifier:    failureNotifier,
				runEndNotifier:     runEndNotifier,
				agentRepo:          agentRepository,
				workerTasks:        workerTasks,
				agentWorkflows:     agentWorkflows,
			}
		},
	}
}

type (
	// WorkflowHandler defines the WorkflowHandler actor
	WorkflowHandler struct {
		act.Actor

		config             *config.Config
		graphService       services.GraphService
		workflowRepository repositories.WorkflowRepository
		journalRepo        repositories.JournalRepository
		awakeableRepo      repositories.AwakeableRepository
		traceRepo          repositories.TraceRepository
		eventBus           events.EventBus
		fuseMetrics        *metrics.FuseMetrics
		tracingProvider    *tracing.Provider
		secretStore        secrets.SecretStore
		claimRepo          repositories.ClaimRepository
		accepted           *services.AcceptedWorkflows
		tracker            *activity.Tracker
		tracked            bool // counted by tracker as running
		startSlots         chan struct{}
		approvalRepo       repositories.ApprovalRepository
		contracts          *contract.Checker
		waiting            *runwait.Hub // told when what callers wait for may have changed
		slots              repositories.SlotRepository
		holdsSlot          bool // counts against the concurrency limit of its schema
		debounces          repositories.DebounceRepository
		waitsIn            waitingPlace                  // set while it waits for its turn; this instance is about to stop
		leaving            bool                          // this instance is about to stop and the workflow goes on in another one
		failing            bool                          // this instance is here to end the workflow in error
		silences           int                           // what the tracker said when this node claimed the workflow
		signalStore        repositories.SignalRepository // nil with the memory driver
		failureNotifier    services.FailureNotifier
		runEndNotifier     services.RunEndNotifier
		// failedNode and failReason say why the workflow ended in error.
		failedNode, failReason string
		agentRepo              repositories.AgentRepository
		workerTasks            *services.WorkerTaskService
		agentWorkflows         ai.WorkflowStore // the workflows that agents wrote

		workflow       *internalworkflow.Workflow
		executionTimer *ExecutionTimer
		// waits maps the exec ID of each system/wait step in progress to its awakeable ID.
		waits map[string]string
		// parkedAgents holds the agent steps that stopped until their slow tools have an outcome,
		// and agentWaits the calls of those tools this process follows (ADR-0071).
		parkedAgents map[workflow.ExecID]struct{}
		agentWaits   map[workflow.ExecID]struct{}

		// OTel root span covering the entire workflow lifetime.
		rootSpan trace.Span
		spanCtx  context.Context

		// ForEach tracking: one ForEachState per active foreach execID.
		forEachStates map[string]*internalworkflow.ForEachState
		// iterThreadToForEach maps a live iteration thread ID back to its parent
		// foreach execID so the completion handler can find the ForEachState.
		iterThreadToForEach map[uint16]string

		// retries holds how to call off the next try of each step that failed and waits for it.
		retries map[string]gen.CancelFunc
	}

	// WorkflowHandlerInitArgs defines the typed arguments for the WorkflowHandler Actor Init message
	WorkflowHandlerInitArgs struct {
		schemaID    string
		workflowID  workflow.ID
		environment string
		input       map[string]any
		cancel      bool   // end a workflow that waited for a slot
		failure     string // end the workflow in error for this reason
	}
)

// maxConcurrentStarts bounds how many workflows of this node load and save their first state at
// once, so recovering many after a restart does not flood the database and the object store.
const maxConcurrentStarts = 32

// startWorkflowMsg starts the workflow. Init sends it, so it comes before any other message.
type startWorkflowMsg struct {
	args WorkflowHandlerInitArgs
	// failedSaves counts the tries in which a new workflow could not be saved.
	failedSaves int
}

// startStepMsg runs a step of the handler: the first one of a foreach iteration, or the next try of one.
type startStepMsg struct {
	action *workflowactions.RunFunctionAction
}

// A new workflow that cannot be saved, as when the database does not answer for a moment, is tried
// again: nothing else remembers it.
const (
	saveRetryDelay  = 2 * time.Second
	maxSaveAttempts = 15
)

// Init is called whenever a WorkflowHandler actor is being initialized. The workflow starts in the
// first message and not here: the workflow supervisor waits for Init, so the requests that a start
// makes would hold every other trigger of this node (ADR-0066).
func (a *WorkflowHandler) Init(args ...any) error {
	a.Log().Debug("starting process %s", a.PID())
	a.executionTimer = NewExecutionTimer()
	a.waits = make(map[string]string)
	a.parkedAgents = make(map[workflow.ExecID]struct{})
	a.agentWaits = make(map[workflow.ExecID]struct{})
	a.spanCtx = context.Background()
	a.forEachStates = make(map[string]*internalworkflow.ForEachState)
	a.iterThreadToForEach = make(map[uint16]string)

	if len(args) != 1 {
		return fmt.Errorf("workflow actor init args must be 1 == [WorkflowHandlerInitArgs]")
	}
	initArgs, ok := args[0].(WorkflowHandlerInitArgs)
	if !ok {
		return fmt.Errorf("workflow actor init args must be 1 == [WorkflowHandlerInitArgs]; got %T", args[0])
	}
	a.Log().AddFields(gen.LogField{Name: "workflow", Value: initArgs.workflowID})
	if err := a.Send(a.PID(), startWorkflowMsg{args: initArgs}); err != nil {
		return fmt.Errorf("failed to schedule the workflow start: %w", err)
	}
	a.tracker.WorkflowStarted()
	a.tracked = true
	return nil
}

// untrack tells the tracker, once, that this node no longer runs the workflow.
func (a *WorkflowHandler) untrack() {
	if a.tracked {
		a.tracked = false
		a.tracker.WorkflowStopped()
	}
}

func (a *WorkflowHandler) start(msg startWorkflowMsg) {
	a.startSlots <- struct{}{}
	defer func() { <-a.startSlots }()

	id := msg.args.workflowID
	accepted := a.takeAccepted(id)
	var stored *internalworkflow.Workflow
	if !accepted {
		var found bool
		if stored, found = a.find(id); !found {
			return
		}
	}
	saved := stored != nil
	switch {
	case accepted:
		if err := a.graphService.EnsureNodeMetadata(a.workflow.Graph()); err != nil {
			a.Log().Error("failed to populate graph node metadata for workflow %s: %s", id, err)
			a.stopInstance(id, "start-failed")
			return
		}
	case saved:
		if !a.load(stored) {
			return
		}
	case msg.args.failure != "":
		a.Log().Error("workflow %s is gone, so it cannot end in error", id)
		a.stopInstance(id, "start-failed")
		return
	case !a.create(msg):
		return
	}
	a.Log().AddFields(gen.LogField{Name: "schema", Value: a.workflow.Schema().ID})
	// Claim this workflow for this node before running it; if another live node owns it, bow out so
	// we don't run a duplicate and the claim sweep of other nodes cannot steal it (ADR-0018, #89).
	if !accepted && !a.claimForThisNode(id) {
		return
	}
	// The environment is the one saved with the workflow, so resolution stays deterministic across
	// restart and recovery (ADR-0031).
	a.workflow.SetSecretResolver(a.newSecretResolver(a.workflow.Environment()))
	if saved && !a.loadJournal(msg.args.cancel) {
		return
	}
	if msg.args.cancel {
		a.startRootSpan()
		// An undo needs the outputs of the steps.
		a.cancelWorkflow(a.tracker.Unreadable(id.String()))
		a.tracker.SetUnreadable(id.String(), false)
		return
	}
	if msg.args.failure != "" {
		if a.isTerminalState() {
			a.stopInstance(id, "ended")
			return
		}
		a.failing = true
		a.startRootSpan()
		if !a.finishInterruptedEnd() {
			a.completeWithError("", msg.args.failure)
		}
		return
	}
	if !a.enterDebounce(msg.args) || !a.enterConcurrencyLimit(msg.args) {
		return
	}
	a.startRootSpan()

	if a.finishInterruptedEnd() {
		return
	}
	if a.workflow.ResumeUndo() {
		a.resumeUndo()
		return
	}
	if a.workflow.State() == internalworkflow.StateUntriggered {
		if err := a.checkInput(); err != nil {
			a.completeWithError("", err.Error())
			return
		}
		// The input is not logged: it can hold personal data. The execution trace has it.
		a.Log().Info("workflow %s of schema %s started", id, a.workflow.Schema().ID)
		action := a.workflow.Start()
		if t := action.Type(); t == workflowactions.ActionRunFunction || t == workflowactions.ActionRunParallelFunctions {
			a.markRunning() // now, so that it is stored together with the first step
		}
		a.persistJournal()
		a.startWorkflowTimeout()
		a.handleWorkflowAction(action)
	} else {
		a.Log().Info("workflow %s of schema %s resumed, it was %s", id, a.workflow.Schema().ID, a.workflow.State())
		unfinished := !a.isTerminalState() && a.workflow.Journal().LastSequence() > 0
		a.dropWorkerTasks(a.workflow.AbandonedWorkerSteps()...)
		action := a.workflow.Resume()
		a.persistJournal() // what Resume added is stored before it runs
		a.closeAbandonedWaits()
		if unfinished && action.Type() == workflowactions.ActionNoop && a.workflow.AllThreadsFinished() {
			// The node stopped after the last step and before it wrote the end.
			a.checkWorkflowCompletion()
			return
		}
		a.handleWorkflowAction(action)
		a.resumeApprovals()
	}
	// Persist the (possibly advanced) state so the DB row reads running/sleeping, not a stale
	// untriggered (status accuracy + recovery + lease reclaim) (ADR-0018).
	a.persistWorkflowState()
}

// checkInput checks the input of a workflow that is about to start, whatever triggered it. It comes
// from the journal, because the message that starts a saved workflow may have only its id.
func (a *WorkflowHandler) checkInput() error {
	entries := a.workflow.Journal().Entries()
	if _, started := internalworkflow.TriggerInput(entries); started {
		return nil
	}
	input, _ := internalworkflow.AcceptedInput(entries)
	return checkContract("the input", "the workflow", func() error {
		return a.contracts.Input(a.workflow.Schema(), input)
	})
}

// finishInterruptedEnd stores the end of a workflow whose node stopped after the journal had the end
// and before the workflow itself had it. Nothing is left to run then, so it would stay open forever.
// An ended workflow that is stored as such is here for a retry and is left alone.
func (a *WorkflowHandler) finishInterruptedEnd() bool {
	if a.isTerminalState() || !a.workflow.ReplayEnded() {
		return false
	}
	if a.workflow.State() == internalworkflow.StateError {
		if a.failedNode, a.failReason = a.workflow.FailReason(); a.failReason == "" {
			node, result := a.workflow.LastFailure()
			a.failedNode, a.failReason = node, failureReason(result)
		}
	}
	a.sendWorkflowCompleted()
	return true
}

// takeAccepted takes the workflow that this node saved and claimed a moment ago, for a trigger, so that
// it is not read back. The claim has to be fresh: no other node may have taken the workflow since.
func (a *WorkflowHandler) takeAccepted(id workflow.ID) bool {
	silences := a.tracker.Silences() // before Take, so that a silence after it still asks for a new claim
	wf := a.accepted.Take(id, a.config.HA.LeaseTimeout/2)
	if wf == nil {
		return false
	}
	a.silences = silences
	a.refreshHeartbeat()
	a.workflow = wf
	return true
}

// find reads a saved workflow, nil when it is new. When that fails it stops this instance and returns
// false.
func (a *WorkflowHandler) find(id workflow.ID) (wf *internalworkflow.Workflow, ok bool) {
	err := a.waitForStorage(id, func() (err error) {
		wf, err = a.workflowRepository.Get(id.String())
		return err
	})
	switch {
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		return nil, true
	case err != nil || wf == nil:
		a.Log().Error("failed to load workflow %s: %v", id, err)
		a.stopInstance(id, "start-failed")
		return nil, false
	}
	return wf, true
}

// load prepares a saved workflow to run here. When it fails the claim stays in place, and the
// OpenRunWatch starts the workflow again.
func (a *WorkflowHandler) load(wf *internalworkflow.Workflow) bool {
	if err := a.graphService.EnsureNodeMetadata(wf.Graph()); err != nil {
		a.Log().Error("failed to populate graph node metadata for workflow %s: %s", wf.ID(), err)
		a.stopInstance(wf.ID(), "start-failed")
		return false
	}
	a.workflow = wf
	return true
}

func (a *WorkflowHandler) loadJournal(cancel bool) bool {
	id := a.workflow.ID()
	var entries []internalworkflow.JournalEntry
	err := a.waitForStorage(id, func() (err error) {
		entries, err = a.journalRepo.LoadAll(id.String())
		return err
	})
	// The workflow is not ended here: with a wrong bucket in the settings, every open one would be.
	unreadable := errors.Is(err, objectstore.ErrObjectNotFound)
	a.tracker.SetUnreadable(id.String(), unreadable)
	if unreadable && cancel {
		a.Log().Warning("cancelling workflow %s without its history: %s", id, err)
		entries, err = a.journalRepo.LoadSteps(id.String())
	}
	if err != nil {
		a.Log().Error("failed to load journal for workflow %s: %s", id, err)
		a.leaving = true
		a.stopInstance(id, "start-failed")
		return false
	}
	// The memory driver keeps an accepted workflow with its journal, which is not stored yet.
	if len(entries) > 0 || a.workflow.State() != internalworkflow.StateUntriggered {
		a.workflow.Journal().LoadFrom(entries)
	}
	return true
}

// create saves the workflow of a trigger that nobody saved before, such as a queue message or a
// sub-workflow.
func (a *WorkflowHandler) create(msg startWorkflowMsg) bool {
	args := msg.args
	var graph *internalworkflow.Graph
	err := a.waitForStorage(args.workflowID, func() (err error) {
		graph, err = a.graphService.FindByID(args.schemaID)
		return err
	})
	if err != nil {
		a.Log().Error("failed to get graph for schema id %s: %s", args.schemaID, err)
		a.stopInstance(args.workflowID, "start-failed")
		return false
	}
	env := args.environment
	if env == "" {
		env = a.config.Environment
	}
	wf := internalworkflow.New(args.workflowID, graph, env)
	wf.Accept(args.input)
	err = a.workflowRepository.Create(wf)
	if err == nil {
		a.workflow = wf
		a.Log().Debug("created new workflow with id %s", args.workflowID)
		return true
	}
	if errors.Is(err, repositories.ErrWorkflowExists) {
		// Another node created the same id first (for example a queue message received
		// by two replicas): leave its row alone and stop this instance.
		a.Log().Info("workflow %s was created by another instance; not running it here", args.workflowID)
		a.stopInstance(args.workflowID, "created-elsewhere")
		return false
	}
	a.Log().Error("failed to save workflow for id %s: %s", args.workflowID, err)
	msg.failedSaves++
	if msg.failedSaves < maxSaveAttempts || repositories.Unavailable(err) {
		if _, sendErr := a.SendAfter(a.PID(), msg, saveRetryDelay); sendErr == nil {
			return false
		}
	}
	a.Log().Error("giving up on workflow %s: it could not be saved in %d attempts", args.workflowID, msg.failedSaves)
	a.stopInstance(args.workflowID, "start-failed")
	return false
}

// stopInstance ends this instance tree without touching the persisted state of the workflow.
func (a *WorkflowHandler) stopInstance(workflowID workflow.ID, reason string) {
	if err := a.Send(a.Parent(), messaging.NewWorkflowCompletedMessage(workflowID, reason)); err != nil {
		a.Log().Error("failed to stop the instance of workflow %s: %s", workflowID, err)
	}
}

// newSecretResolver builds a secret resolver scoped to the workflow's environment, falling
// back to the engine default when none was recorded (ADR-0031). Each workflow gets its own
// resolver so different executions can resolve against different environments.
func (a *WorkflowHandler) newSecretResolver(environment string) secrets.Resolver {
	if environment == "" {
		environment = a.config.Environment
	}
	return secrets.NewResolver(a.secretStore, environment)
}

// startRootSpan begins the OTel root span for this workflow and increments active workflow metrics.
// Must be called after a.workflow is set.
func (a *WorkflowHandler) startRootSpan() {
	a.spanCtx, a.rootSpan = a.tracingProvider.StartSpan(
		context.Background(),
		"workflow.execute",
		attribute.String("workflow.id", a.workflow.ID().String()),
		attribute.String("workflow.schema_id", a.workflow.Graph().ID()),
	)
	a.fuseMetrics.WorkflowsActive.Inc()
}

// HandleMessage processes messages that are sent to a WorkflowHandler actor
func (a *WorkflowHandler) HandleMessage(from gen.PID, message any) error {
	defer a.recoverLeft()
	return a.handleMessage(from, message)
}

func (a *WorkflowHandler) handleMessage(from gen.PID, message any) error {
	switch own := message.(type) {
	case startWorkflowMsg:
		a.start(own)
		return nil
	case retryUndoMsg:
		if !a.leaving {
			a.retryUndo(own)
		}
		return nil
	}
	if stepMsg, ok := message.(startStepMsg); ok {
		a.handleStartStep(stepMsg)
		return nil
	}
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return nil
	}
	a.Log().Debug("got message from %s - %s", from, msg.Type)
	if a.workflow == nil {
		a.Log().Warning("ignoring %s: the workflow did not start", msg.Type)
		return nil
	}
	if a.leaving {
		a.passOn(msg)
		return nil
	}
	if a.waitsIn != nil {
		a.handleMsgWhileWaiting(msg)
		return nil
	}
	if a.workflow.Undoing() {
		a.handleMsgWhileUndoing(msg)
		return nil
	}

	switch msg.Type {
	case messaging.FunctionResult:
		return a.handleMsgFunctionResult(msg)
	case messaging.AsyncFunctionResult:
		return a.handleMsgAsyncFunctionResult(msg)
	case messaging.Timeout:
		return a.handleMsgTimeout(msg)
	case messaging.ApprovalExpired:
		return a.handleMsgApprovalExpired(msg)
	case messaging.WorkflowTimeout:
		return a.handleMsgWorkflowTimeout()
	case messaging.CancelWorkflow:
		return a.handleMsgCancelWorkflow(msg)
	case messaging.SleepWakeUp:
		return a.handleMsgSleepWakeUp(msg)
	case messaging.AwakeableResolvedMsg:
		return a.handleMsgAwakeableResolved(msg)
	case messaging.SubWorkflowCompleted:
		return a.handleMsgSubWorkflowCompleted(msg)
	case messaging.RetryNode:
		return a.handleMsgRetryNode(msg)
	case messaging.AgentWaitDue:
		return a.handleMsgAgentWaitDue(msg)
	}

	return nil
}

// Terminate is called whenever a WorkflowHandler actor gets terminated
func (a *WorkflowHandler) Terminate(reason error) {
	a.untrack()
	a.Log().Debug("%s terminated with reason: %s", a.PID(), reason)
	if !errors.Is(reason, gen.TerminateReasonKill) { // a killed process can still be reading its mailbox
		a.passOnUnread(a.Mailbox().Main)
	}
}

func (a *WorkflowHandler) handleMsgFunctionResult(msg messaging.Message) error {
	fnResultMsg, ok := msg.Args.(messaging.FunctionResultMessage)
	if !ok {
		a.Log().Error("failed to get function result: got %T", msg.Args)
	}

	if a.isTerminalState() {
		a.Log().Warning("ignoring function result for %s workflow %s", a.workflow.State(), a.workflow.ID())
		return nil
	}
	if w, handled := a.takeAgentWait(fnResultMsg.ExecID, msg); handled {
		return nil
	} else if w != nil {
		if fnResultMsg.Result.Async {
			a.acceptWait(w)
		} else {
			a.finishWait(w, fnResultMsg.Result.Output)
		}
		return nil
	}
	if !a.workflow.IsCurrentExec(fnResultMsg.ExecID) {
		a.Log().Warning("ignoring late or duplicate result for exec %s of workflow %s", fnResultMsg.ExecID, a.workflow.ID())
		if fnResultMsg.Result.Async && a.workflow.IsWorkerStep(fnResultMsg.ExecID) {
			a.dropWorkerTasks(fnResultMsg.ExecID) // it timed out before it was stored for the workers
		}
		return nil
	}

	delete(a.retries, fnResultMsg.ExecID.String())
	if !fnResultMsg.Result.Async || !a.workflow.IsWorkerStep(fnResultMsg.ExecID) {
		// The timeout of a step that waits for a worker ends with the result of the worker.
		a.cancelExecutionTimeout(fnResultMsg.ExecID)
	}
	if entry, _ := a.workflow.AuditLog().Get(fnResultMsg.ExecID.String()); fnResultMsg.Result.Async && entry.Result != nil && entry.Result.IsAccepted() {
		return nil // an agent that was started again: the journal has this already
	}
	isResponse := a.isFunction(fnResultMsg.ExecID, system.RespondFullFunctionID)
	if isResponse {
		a.checkResponse(&fnResultMsg.Result.Output)
	}
	a.workflow.SetResultFor(fnResultMsg.ExecID, &fnResultMsg.Result)

	if fnResultMsg.Result.Async {
		a.Log().Debug("got async function result for workflow %s, execID %s", fnResultMsg.WorkflowID, fnResultMsg.ExecID)
		a.persistJournal()
		a.waitForApproval(fnResultMsg.ExecID)
		return nil
	}
	if fnResultMsg.Result.Output.Status != workflow.FunctionSuccess {
		a.goOnAfterFailure(fnResultMsg.ThreadID, fnResultMsg.ExecID)
		return nil
	}

	action := a.workflow.Next(fnResultMsg.ThreadID)
	a.persistJournal()
	if isResponse {
		// Whoever waits for the reply gets it now, on any replica, while the workflow goes on.
		a.persistWorkflowState()
	}
	a.advance(fnResultMsg.ThreadID, action)
	return nil
}

// checkResponse makes a system/respond step fail when it answers with a body that does not fit the
// output of the workflow. A reply that reports an error is not the result, so it is not checked, and
// neither is one of a workflow whose result is another value.
func (a *WorkflowHandler) checkResponse(output *workflow.FunctionOutput) {
	schema := a.workflow.Schema()
	if output.Status != workflow.FunctionSuccess || schema.Output == nil || schema.Output.Value != "" {
		return
	}
	response := internalworkflow.ResponseFrom(output.Data)
	if response.Failed() {
		return
	}
	err := checkContract("the reply", "the output of the workflow", func() error {
		return a.contracts.Output(schema, response.Body)
	})
	if err != nil {
		*output = workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()})
	}
}

func (a *WorkflowHandler) handleMsgAsyncFunctionResult(msg messaging.Message) error {
	fnResultMsg, ok := msg.Args.(messaging.AsyncFunctionResultMessage)
	if !ok {
		a.Log().Error("failed to get async function result: got %T", msg.Args)
	}

	if a.isTerminalState() {
		a.Log().Warning("ignoring async function result for %s workflow %s", a.workflow.State(), a.workflow.ID())
		return nil
	}
	if w, handled := a.takeAgentWait(fnResultMsg.ExecID, msg); handled {
		return nil
	} else if w != nil {
		a.finishWait(w, fnResultMsg.Output)
		return nil
	}
	if !a.workflow.IsCurrentExec(fnResultMsg.ExecID) || a.isOfEarlierTry(fnResultMsg) {
		a.Log().Warning("ignoring late or duplicate result for exec %s of workflow %s", fnResultMsg.ExecID, a.workflow.ID())
		return nil
	}

	a.cancelExecutionTimeout(fnResultMsg.ExecID)
	if fnResultMsg.Output.Status == workflow.FunctionWaiting && a.agentRepo != nil {
		a.parkAgent(fnResultMsg.ExecID)
		return nil
	}
	a.workflow.SetResultFor(fnResultMsg.ExecID, &workflow.FunctionResult{
		Async:  true,
		Output: fnResultMsg.Output,
	})
	if fnResultMsg.Output.Status != workflow.FunctionSuccess {
		a.Log().Error(
			"async function result for workflow %s, execID %s failed with status %s",
			fnResultMsg.WorkflowID,
			fnResultMsg.ExecID,
			fnResultMsg.Output.Status,
		)
		action := a.workflow.HandleNodeFailure(fnResultMsg.ExecID.Thread(), fnResultMsg.ExecID)
		if action == nil {
			a.completeWithStepError(fnResultMsg.ExecID)
			return nil
		}
		a.persistJournal()
		a.handleWorkflowAction(action)
		return nil
	}

	action := a.workflow.Next(fnResultMsg.ExecID.Thread())
	a.persistJournal()
	a.advance(fnResultMsg.ExecID.Thread(), action)
	return nil
}

// isOfEarlierTry reports whether a worker answers for a try of the step that already failed, as when
// it timed out.
func (a *WorkflowHandler) isOfEarlierTry(msg messaging.AsyncFunctionResultMessage) bool {
	return msg.Retry != nil && *msg.Retry != a.workflow.FailedTries(msg.ExecID)
}

// dropWorkerTasks keeps workers from doing steps whose result nobody waits for any more.
func (a *WorkflowHandler) dropWorkerTasks(execIDs ...workflow.ExecID) {
	if len(execIDs) == 0 {
		return
	}
	if err := a.workerTasks.Drop(context.Background(), a.workflow.ID(), execIDs...); err != nil {
		a.Log().Error("failed to drop the worker tasks of workflow %s: %s", a.workflow.ID(), err)
	}
}

// claimForThisNode claims the workflow for this node before running it (ADR-0018, fixes #89). It
// returns true when this node owns the workflow and may run it. On loss (another live node already
// owns it) it stops this duplicate instance tree by telling the instance supervisor the workflow is
// done here — without touching the workflow's persisted state — and returns false. In non-HA /
// memory mode the claim is a no-op that always succeeds. Without an answer of the database it waits.
func (a *WorkflowHandler) claimForThisNode(wfID workflow.ID) bool {
	owned := false
	err := a.waitForStorage(wfID, func() (err error) {
		owned, err = a.claim(wfID)
		return err
	})
	if err != nil {
		a.Log().Info("workflow %s does not start here: %s", wfID, err)
	} else if !owned {
		a.Log().Info("workflow %s is owned by another node; not running it here", wfID)
	}
	if !owned {
		a.leaving = true
		a.stopInstance(wfID, "claimed-elsewhere")
	}
	return owned
}

// refreshHeartbeat sends a heartbeat before the claim when the last one is old, as on a node that
// was idle (ADR-0051). Other nodes would take it for dead and release the workflow otherwise.
func (a *WorkflowHandler) refreshHeartbeat() {
	if !a.config.HA.Enabled || !a.tracker.HeartbeatOlderThan(a.config.HA.LeaseTimeout/2) {
		return
	}
	host, port := heartbeatAddress(a.config)
	if err := a.claimRepo.Heartbeat(resolveNodeID(a.config), host, port); err != nil {
		a.Log().Error("heartbeat before claim failed: %s", err)
		return
	}
	a.tracker.HeartbeatSent()
}

// resolveNodeID returns this node's HA identifier (HA_NODE_ID, else hostname).
func resolveNodeID(cfg *config.Config) string {
	return cfg.HA.EffectiveNodeID()
}

func (a *WorkflowHandler) buildTrace() *internalworkflow.ExecutionTrace {
	trace := internalworkflow.BuildTrace(
		a.workflow.ID().String(),
		a.workflow.Graph().ID(),
		a.workflow.Journal().Entries(),
	)
	if trace.TriggeredAt.IsZero() {
		// Cancelled while it waited for a concurrency slot: it never started.
		now := time.Now()
		trace.TriggeredAt, trace.CompletedAt, trace.Status = now, &now, a.workflow.State()
	}
	return trace
}

func (a *WorkflowHandler) publishLifecycleEvent() {
	var eventType string
	switch a.workflow.State() {
	case internalworkflow.StateFinished:
		eventType = events.EventWorkflowCompleted
	case internalworkflow.StateError:
		eventType = events.EventWorkflowFailed
	case internalworkflow.StateCancelled:
		eventType = events.EventWorkflowCancelled
	default:
		return
	}

	a.publishRunEnd(eventType)
	a.publishRunEnd(events.EventWorkflowEnded)
}

// publishRunEnd tells the workflows that follow this one that its run ended. A run that is retried ends
// again at a later place in the journal, so that end counts as another event.
func (a *WorkflowHandler) publishRunEnd(eventType string) {
	if !a.eventBus.HasSubscribers(eventType) {
		return
	}
	// A workflow that another replica started does not have its metadata in memory.
	metadata, err := a.workflowRepository.FindRunMetadata(a.workflow.ID().String())
	if err != nil {
		a.Log().Warning("the event of the end of %s goes without the metadata of the run: %s", a.workflow.ID(), err)
	}
	event := events.Event{
		Type:   eventType,
		Source: fmt.Sprintf("%s:%d", a.workflow.ID(), a.workflow.Journal().LastSequence()),
		Data:   runEndEvent(a.workflow, metadata, a.failedNode, a.failReason),
	}
	if err := a.eventBus.Publish(event); err != nil {
		a.Log().Error("failed to publish lifecycle event for %s: %s", a.workflow.ID(), err)
	}
}

func (a *WorkflowHandler) checkWorkflowCompletion() {
	if !a.workflow.AllThreadsFinished() {
		a.Log().Debug("noop action but not all threads finished yet")
		return
	}
	if err := a.checkResult(); err != nil {
		a.completeWithError("", err.Error())
		return
	}
	a.workflow.SetState(internalworkflow.StateFinished)
	a.sendWorkflowCompleted()
}

func (a *WorkflowHandler) checkResult() error {
	schema, outputs := a.workflow.Schema(), a.workflow.AggregatedOutputSnapshot()
	if schema.AnsweredFailure(outputs) {
		return nil
	}
	return checkContract("the result", "the output of the workflow", func() error {
		return a.contracts.Output(schema, schema.Result(outputs))
	})
}

// completeWithStepError ends the workflow because of a step that failed and has no error edge.
func (a *WorkflowHandler) completeWithStepError(execID workflow.ExecID) {
	nodeID, reason := "", failureReason(nil)
	if entry, exists := a.workflow.AuditLog().Get(execID.String()); exists {
		nodeID, reason = entry.FunctionNodeID, failureReason(entry.Result)
	}
	a.completeWithError(nodeID, reason)
}

func failureReason(result *workflow.FunctionResult) string {
	if result == nil || result.Output.Data["error"] == nil {
		return "the step failed without an error message"
	}
	return fmt.Sprintf("%v", result.Output.Data["error"])
}

// completeWithError ends the workflow in error, after it undid the steps that say how. nodeID is empty
// when no single node failed.
func (a *WorkflowHandler) completeWithError(nodeID, reason string) {
	if a.startUndo(internalworkflow.StateError, nodeID, reason) {
		return
	}
	a.failedNode, a.failReason = nodeID, reason
	if nodeID == "" {
		a.workflow.Fail(reason)
	} else {
		a.workflow.SetState(internalworkflow.StateError)
	}
	a.persistJournal()
	a.sendWorkflowCompleted()
}

func (a *WorkflowHandler) isTerminalState() bool {
	s := a.workflow.State()
	return s == internalworkflow.StateFinished || s == internalworkflow.StateError || s == internalworkflow.StateCancelled
}

func (a *WorkflowHandler) sendWorkflowCompleted() {
	a.cancelWaits() // a parallel step may still wait for an answer that nobody would take
	// Record metrics and end OTel root span.
	a.fuseMetrics.WorkflowsActive.Dec()
	switch a.workflow.State() {
	case internalworkflow.StateFinished:
		a.fuseMetrics.WorkflowsCompleted.Inc()
		a.rootSpan.SetStatus(codes.Ok, "")
	case internalworkflow.StateError:
		a.fuseMetrics.WorkflowsFailed.Inc()
		a.rootSpan.SetStatus(codes.Error, "workflow ended in error state")
	case internalworkflow.StateCancelled:
		a.fuseMetrics.WorkflowsCancelled.Inc()
		a.rootSpan.SetStatus(codes.Error, "workflow cancelled")
	}
	a.rootSpan.SetAttributes(attribute.String("workflow.final_state", a.workflow.State().String()))
	a.rootSpan.End()

	// The terminal state goes last: whoever polls the status and sees the workflow ended can read
	// its snapshot and trace right away. Both take the steps from the journal.
	a.persistJournal()
	trace := a.buildTrace()
	a.logEnd(trace)
	a.storeOrLog("trace", func() error { return a.traceRepo.Save(trace) })
	notifyFailure, notifyEnd := a.recordFailure(), a.recordEnd()
	a.dropOpenTurns()
	a.persistWorkflowState()
	a.releaseSlot()
	if notifyFailure {
		a.failureNotifier.Deliver(a.workflow.ID())
	}
	if notifyEnd {
		a.runEndNotifier.Deliver(a.workflow.ID())
	}
	a.publishLifecycleEvent()

	completedMsg := messaging.NewWorkflowCompletedMessage(a.workflow.ID(), a.workflow.State().String())
	if err := a.Send(a.Parent(), completedMsg); err != nil {
		a.Log().Error("failed to send workflow completed message: %s", err)
	}

	// If this is a child workflow, notify the parent
	a.notifyParentIfSubWorkflow()
}

// logStepFailure names the step that failed. The reason can quote the input or the result, so only
// the execution trace has it. It is a warning: the workflow can try again or have an error edge.
func (a *WorkflowHandler) logStepFailure(execID workflow.ExecID) {
	nodeID, functionID := "", ""
	if entry, exists := a.workflow.AuditLog().Get(execID.String()); exists {
		nodeID = entry.FunctionNodeID
		if node, err := a.workflow.Graph().FindNode(nodeID); err == nil {
			functionID = node.FunctionID()
		}
	}
	a.Log().Warning("step %s (%s) of workflow %s failed, exec %s", nodeID, functionID, a.workflow.ID(), execID)
}

// logEnd writes the one line that tells how a workflow ended.
func (a *WorkflowHandler) logEnd(trace *internalworkflow.ExecutionTrace) {
	took := "an unknown time"
	if trace.CompletedAt != nil {
		took = trace.CompletedAt.Sub(trace.TriggeredAt).Round(time.Millisecond).String()
	}
	log := a.Log().Info
	if a.workflow.State() == internalworkflow.StateError {
		log = a.Log().Warning
	}
	at := ""
	if a.failedNode != "" {
		at = " at step " + a.failedNode
	}
	log("workflow %s of schema %s ended: %s%s after %s, %d step(s)",
		a.workflow.ID(), trace.SchemaID, a.workflow.State(), at, took, len(trace.Steps))
}

// recordFailure stores who has to be told that the workflow failed, before the final state is
// stored, so a crash in between does not lose the notice. It reports whether there is one to send.
func (a *WorkflowHandler) recordFailure() bool {
	if a.failureNotifier == nil || a.workflow.State() != internalworkflow.StateError {
		return false
	}
	recorded := false
	a.storeOrLog("failure notices", func() (err error) {
		recorded, err = a.failureNotifier.Record(a.workflow, a.failedNode, a.failReason)
		return err
	})
	return recorded
}

// recordEnd stores which systems have to be told that the run ended, also before the final state is
// stored. It reports whether there is one to tell.
func (a *WorkflowHandler) recordEnd() bool {
	if a.runEndNotifier == nil {
		return false
	}
	recorded := false
	a.storeOrLog("end notices", func() (err error) {
		recorded, err = a.runEndNotifier.Record(a.workflow, a.failedNode, a.failReason)
		return err
	})
	return recorded
}

func (a *WorkflowHandler) handleMsgRetryNode(msg messaging.Message) error {
	retryMsg, err := msg.RetryNodeMessage()
	if err != nil {
		a.Log().Error("failed to parse retry node message: %s", err)
		return nil
	}

	a.Log().Info("manual retry requested for exec %s in workflow %s", retryMsg.ExecID, retryMsg.WorkflowID)
	// The claim ended with the workflow. Without it another replica could run it again, or already
	// does, for a second retry request.
	if !a.claimForThisNode(retryMsg.WorkflowID) {
		return nil
	}

	action, retryErr := a.workflow.RetryNode(retryMsg.ExecID)
	if retryErr != nil {
		a.Log().Error("retry node failed for exec %s: %s", retryMsg.ExecID, retryErr)
		return nil
	}

	a.persistWorkflowState()
	a.takeSlot()
	a.handleWorkflowAction(action)
	return nil
}

func (a *WorkflowHandler) handleMsgTimeout(msg messaging.Message) error {
	timeoutMsg, ok := msg.Args.(messaging.TimeoutMessage)
	if !ok {
		return nil
	}

	if !a.executionTimer.Expire(timeoutMsg.ExecID) || !a.expireWait(timeoutMsg.ExecID) {
		a.Log().Debug("ignoring timeout for exec %s: the step already ended", timeoutMsg.ExecID)
		return nil
	}
	return a.failTimedOutStep(workflow.ExecID(timeoutMsg.ExecID))
}

func (a *WorkflowHandler) failTimedOutStep(execID workflow.ExecID) error {
	a.Log().Warning("execution timeout for exec %s", execID)
	if a.workflow.IsWorkerStep(execID) {
		a.dropWorkerTasks(execID)
	}

	// Feed a timeout error through normal error handling
	a.workflow.SetTimedOut(execID)

	action := a.workflow.HandleNodeFailure(execID.Thread(), execID)
	if action == nil {
		a.completeWithStepError(execID)
		return nil
	}
	a.persistJournal()
	a.handleWorkflowAction(action)
	return nil
}

func (a *WorkflowHandler) handleMsgCancelWorkflow(msg messaging.Message) error {
	cancelMsg, ok := msg.Args.(messaging.CancelWorkflowMessage)
	if !ok {
		return nil
	}

	currentState := a.workflow.State()
	if currentState == internalworkflow.StateFinished ||
		currentState == internalworkflow.StateError ||
		currentState == internalworkflow.StateCancelled {
		a.Log().Warning("cannot cancel workflow %s in state %s", cancelMsg.WorkflowID, currentState)
		return nil
	}

	a.cancelWorkflow(cancelMsg.SkipUndo)
	return nil
}

// cancelWorkflow ends the workflow as cancelled, after it undid the steps that say how, unless
// skipUndo is set.
func (a *WorkflowHandler) cancelWorkflow(skipUndo bool) {
	if !skipUndo && a.startUndo(internalworkflow.StateCancelled, "", "") {
		return
	}
	a.workflow.SetState(internalworkflow.StateCancelled)
	a.executionTimer.CancelAll()
	a.persistJournal()
	a.cancelChildren(skipUndo)
	a.sendWorkflowCompleted()
}

// cancelChildren passes a cancel on to the active sub-workflows.
func (a *WorkflowHandler) cancelChildren(skipUndo bool) {
	var children []*internalworkflow.SubWorkflowRef
	a.storeOrLog("cancel of the sub-workflows", func() (err error) {
		children, err = a.workflowRepository.FindActiveSubWorkflows(a.workflow.ID().String())
		return err
	})
	for _, child := range children {
		a.cancelChild(child.ChildWorkflowID, skipUndo)
	}
}

func (a *WorkflowHandler) cancelChild(childID workflow.ID, skipUndo bool) {
	msg := messaging.NewCancelWorkflowMessage(childID, "parent cancelled")
	if skipUndo {
		msg = messaging.NewCancelWithoutUndoMessage(childID, "parent cancelled")
	}
	if err := a.Send(actornames.WorkflowSupervisorName, msg); err != nil {
		a.Log().Error("failed to cascade cancel to sub-workflow %s: %s", childID, err)
	}
}

func (a *WorkflowHandler) handleMsgWorkflowTimeout() error {
	a.completeWithError("", "the workflow did not finish within its timeout")
	return nil
}

// startExecutionTimeout starts the timeout of a step, if its node has one, that begins after delay.
func (a *WorkflowHandler) startExecutionTimeout(execID workflow.ExecID, delay time.Duration) {
	entry, exists := a.workflow.AuditLog().Get(execID.String())
	if !exists {
		return
	}
	node, err := a.workflow.Graph().FindNode(entry.FunctionNodeID)
	if err != nil || node.Schema().Timeout == nil || node.Schema().Timeout.Execution == 0 {
		return
	}
	a.executionTimer.Start(a, a.PID(), execID.String(), delay+node.Schema().Timeout.Execution.Duration())
}

func (a *WorkflowHandler) cancelExecutionTimeout(execID workflow.ExecID) {
	a.executionTimer.Cancel(execID.String())
}

func (a *WorkflowHandler) startWorkflowTimeout() {
	schema := a.workflow.Schema()
	if schema.Timeout == nil || schema.Timeout.Total == 0 {
		return
	}
	timeoutMsg := messaging.NewWorkflowTimeoutMessage(a.workflow.ID())
	if _, err := a.SendAfter(a.PID(), timeoutMsg, schema.Timeout.Total.Duration()); err != nil {
		a.Log().Error("failed to set workflow timeout: %s", err)
	}
}

// markRunning records that the workflow runs, once: a step that follows another changes nothing.
func (a *WorkflowHandler) markRunning() {
	if a.workflow.State() != internalworkflow.StateRunning {
		a.workflow.SetState(internalworkflow.StateRunning)
	}
}

// advance runs what Next returned for a thread after one of its nodes got a result. Nothing left to
// run means the thread ended, which finishes a foreach iteration or, maybe, the workflow.
func (a *WorkflowHandler) advance(threadID uint16, action workflowactions.Action) {
	if action.Type() != workflowactions.ActionNoop {
		a.handleWorkflowAction(action)
		return
	}
	if !a.handleForEachIterationComplete(threadID) {
		a.checkWorkflowCompletion()
	}
}

func (a *WorkflowHandler) handleWorkflowAction(action workflowactions.Action) {
	switch action.Type() {
	case workflowactions.ActionRunFunction:
		a.handleWorkflowRunFunctionAction(action)
	case workflowactions.ActionRunParallelFunctions:
		for _, runFuncAction := range action.(*workflowactions.RunParallelFunctionsAction).Actions {
			a.handleWorkflowRunFunctionAction(runFuncAction)
		}
	case workflowactions.ActionRunSubWorkflow:
		a.handleSubWorkflowAction(action.(*workflowactions.RunSubWorkflowAction))
	case workflowactions.ActionSleep:
		a.handleSleepAction(action.(*workflowactions.SleepAction))
	case workflowactions.ActionWaitForEvent:
		a.handleWaitForEventAction(action.(*workflowactions.WaitForEventAction))
	case workflowactions.ActionFail:
		fail := action.(*workflowactions.FailAction)
		a.completeWithError(fail.NodeID, fail.Reason)
	case workflowactions.ActionRetryFunction:
		retryAction := action.(*workflowactions.RetryFunctionAction)
		a.Log().Info("scheduling retry attempt %d for exec %s in %s",
			retryAction.Attempt, retryAction.FunctionExecID, retryAction.Delay)
		cancel, err := a.scheduleRetry(retryAction)
		if err != nil {
			a.Log().Error("failed to schedule retry: %s", err)
		} else {
			a.rememberRetry(retryAction.FunctionExecID, cancel)
		}
		if a.workflow.IsWorkerStep(retryAction.FunctionExecID) {
			a.startExecutionTimeout(retryAction.FunctionExecID, retryAction.Delay)
		}
		a.markRunning()
	}
}

func (a *WorkflowHandler) scheduleRetry(action *workflowactions.RetryFunctionAction) (gen.CancelFunc, error) {
	run := &action.RunFunctionAction
	if isHandlerFunction(run.FunctionID) {
		return a.SendAfter(a.PID(), startStepMsg{action: run}, action.Delay)
	}
	return a.SendAfter(WorkflowFuncPoolName(a.workflow.ID()), a.executeFunctionMessage(run), action.Delay)
}

// executeFunctionMessage builds the message that runs a function of this workflow on the pool.
func (a *WorkflowHandler) executeFunctionMessage(action *workflowactions.RunFunctionAction) messaging.Message {
	schema := a.workflow.Schema()
	return messaging.NewExecuteFunctionMessage(messaging.ExecutingWorkflow{
		ID:          a.workflow.ID(),
		SchemaID:    schema.ID,
		Environment: a.workflow.Environment(),
		SpendLimit:  schema.SpendLimit,
		Retry:       a.workflow.FailedTries(action.FunctionExecID),
		AgentTool:   !a.workflow.HasStep(action.FunctionExecID),
		StepKey:     a.workflow.StepKey(action.FunctionExecID),
	}, action, a.tracingProvider.InjectCarrier(a.spanCtx))
}

// failOnInputError fails a step whose input has a value of the wrong type, instead of running its
// function. The failure takes the path of any failed function, so an error edge can catch it.
func (a *WorkflowHandler) failOnInputError(action *workflowactions.RunFunctionAction) bool {
	message := a.workflow.InputError(action.FunctionExecID)
	if message == "" {
		return false
	}
	a.endStep(action, workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": message}))
	return true
}

// endStep gives a step that the handler runs itself its output, in a message as the pool does.
func (a *WorkflowHandler) endStep(action *workflowactions.RunFunctionAction, output workflow.FunctionOutput) {
	resultMsg := messaging.NewFunctionResultMessage(a.workflow.ID(), action.ThreadID, action.FunctionExecID, workflow.FunctionResult{Output: output})
	if err := a.Send(a.PID(), resultMsg); err != nil {
		a.Log().Error("failed to report the result of exec %s: %s", action.FunctionExecID, err)
		return
	}
	a.markRunning()
}

// isHandlerFunction reports whether the handler runs a function itself instead of the pool.
func isHandlerFunction(functionID string) bool {
	switch functionID {
	case system.SleepFullFunctionID, system.WaitFullFunctionID, system.ResumeFullFunctionID, system.SubWorkflowFullFunctionID,
		system.ForEachFullFunctionID:
		return true
	default:
		return false
	}
}

func (a *WorkflowHandler) handleWorkflowRunFunctionAction(action workflowactions.Action) {
	if a.workflow.Undoing() {
		return // a parallel step failed at once, before this one began
	}
	execAction := action.(*workflowactions.RunFunctionAction)
	if next, reused := a.workflow.CompleteReused(execAction.FunctionExecID); reused {
		a.persistJournal()
		if next == nil {
			a.completeWithStepError(execAction.FunctionExecID)
			return
		}
		a.advance(execAction.ThreadID, next)
		return
	}

	if a.failOnInputError(execAction) {
		return
	}

	// Intercept system functions — they are handled directly, not dispatched to the pool
	switch execAction.FunctionID {
	case system.SleepFullFunctionID:
		a.handleSystemSleep(execAction)
		return
	case system.WaitFullFunctionID:
		a.handleSystemWait(execAction)
		return
	case system.ResumeFullFunctionID:
		a.handleSystemResume(execAction)
		return
	case system.SubWorkflowFullFunctionID:
		a.handleSystemSubWorkflow(execAction)
		return
	case system.ForEachFullFunctionID:
		a.handleSystemForEach(execAction)
		return
	}

	workflowPool := WorkflowFuncPoolName(a.workflow.ID())

	a.persistJournal() // the start of the step, if it is not stored yet
	a.startExecutionTimeout(execAction.FunctionExecID, 0)

	execFnMsg := a.executeFunctionMessage(execAction)
	err := a.Send(workflowPool, execFnMsg)
	if err != nil {
		a.Log().Error("failed to send execute function message to %s: %s", workflowPool, err)
		return
	}
	a.markRunning()
}

// --- Sleep / Wait ---

func (a *WorkflowHandler) handleSystemSleep(action *workflowactions.RunFunctionAction) {
	durationStr, _ := action.Args["duration"].(string)
	duration, err := time.ParseDuration(durationStr)
	if err != nil {
		a.failStep(action, fmt.Errorf("invalid sleep duration: %w", err))
		return
	}
	reason, _ := action.Args["reason"].(string)

	a.handleSleepAction(&workflowactions.SleepAction{
		ThreadID: action.ThreadID,
		ExecID:   action.FunctionExecID,
		Duration: duration,
		Reason:   reason,
	})
}

func (a *WorkflowHandler) handleSystemWait(action *workflowactions.RunFunctionAction) {
	wait, err := waitOf(action)
	if err != nil {
		a.failStep(action, err)
		return
	}
	if awakeableID, found := a.journaledAwakeable(action.FunctionExecID); found && a.reattachWait(wait, awakeableID) {
		return
	}
	wait.AwakeableID = uuid.New().String()
	a.handleWaitForEventAction(wait)
}

// waitOf reads the inputs of a system/wait step.
func waitOf(action *workflowactions.RunFunctionAction) (*workflowactions.WaitForEventAction, error) {
	wait := &workflowactions.WaitForEventAction{ThreadID: action.ThreadID, ExecID: action.FunctionExecID}
	var err error
	if timeout, _ := action.Args["timeout"].(string); timeout != "" {
		if wait.Timeout, err = time.ParseDuration(timeout); err != nil {
			return nil, fmt.Errorf("invalid wait timeout: %w", err)
		}
	}
	if key, given := action.Args["key"]; given {
		if wait.Key, err = internalworkflow.WaitKey(key); err != nil {
			return nil, err
		}
	}
	wait.Filter, _ = action.Args["filter"].(string)
	if err := internalworkflow.CheckWaitFilter(wait.Filter); err != nil {
		return nil, err
	}
	return wait, nil
}

// failStep fails a step that the handler runs itself. The failure takes the path of any failed function.
func (a *WorkflowHandler) failStep(action *workflowactions.RunFunctionAction, err error) {
	a.persistJournal() // the start of the step, if it is not stored yet
	a.endStep(action, workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
}

func (a *WorkflowHandler) handleSleepAction(action *workflowactions.SleepAction) {
	a.workflow.SetState(internalworkflow.StateSleeping)
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalSleepStarted,
		ThreadID: action.ThreadID,
		ExecID:   action.ExecID.String(),
		Data:     map[string]any{"duration": action.Duration.String(), "reason": action.Reason},
	})
	a.persistWorkflowState()

	msg := messaging.NewSleepWakeUpMessage(a.workflow.ID(), action.ExecID, action.ThreadID)
	if _, err := a.SendAfter(a.PID(), msg, action.Duration); err != nil {
		a.Log().Error("failed to schedule sleep wake-up: %s", err)
	}
}

func (a *WorkflowHandler) handleWaitForEventAction(action *workflowactions.WaitForEventAction) {
	a.workflow.SetState(internalworkflow.StateSleeping)
	now := time.Now()
	awakeable := &internalworkflow.Awakeable{
		ID:         action.AwakeableID,
		WorkflowID: a.workflow.ID(),
		ExecID:     action.ExecID,
		ThreadID:   action.ThreadID,
		CreatedAt:  now,
		Timeout:    action.Timeout,
		Status:     internalworkflow.AwakeablePending,

		Key:         action.Key,
		Environment: a.workflow.Environment(),
		Filter:      action.Filter,
	}
	if action.Timeout > 0 {
		awakeable.DeadlineAt = now.Add(action.Timeout)
	}
	// The journal goes first: after a crash in between, a restart finds no awakeable under the
	// journaled ID and creates one, instead of leaving an orphan that nobody waits on.
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalAwakeableCreated,
		ThreadID: action.ThreadID,
		ExecID:   action.ExecID.String(),
		Data:     map[string]any{"awakeableId": action.AwakeableID, "timeout": action.Timeout.String()},
	})
	a.persistJournal()
	a.storeOrLog("wait for an event", func() error { return a.awakeableRepo.Save(awakeable) })
	a.persistWorkflowState()

	a.trackWait(action.ExecID, action.AwakeableID, action.Timeout)
}

// trackWait remembers a wait in progress and starts its timeout, if it has one.
func (a *WorkflowHandler) trackWait(execID workflow.ExecID, awakeableID string, timeout time.Duration) {
	a.waits[execID.String()] = awakeableID
	if timeout > 0 {
		a.executionTimer.Start(a, a.PID(), execID.String(), timeout)
	}
}

// journaledAwakeable returns the awakeable already created for a wait step execution, if the
// journal recorded one.
func (a *WorkflowHandler) journaledAwakeable(execID workflow.ExecID) (string, bool) {
	entries := a.workflow.Journal().Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type != internalworkflow.JournalAwakeableCreated || entries[i].ExecID != execID.String() {
			continue
		}
		id, ok := entries[i].Data["awakeableId"].(string)
		return id, ok && id != ""
	}
	return "", false
}

// reattachWait resumes a wait step whose awakeable was created before a restart, so the ID
// already handed out keeps working and the original deadline holds. An awakeable that ended
// while the workflow was down ends the step now, because its message may have been lost. It
// returns false when there is nothing to resume and the step needs a new awakeable.
func (a *WorkflowHandler) reattachWait(action *workflowactions.WaitForEventAction, awakeableID string) bool {
	awakeable, err := a.awakeableRepo.FindByID(awakeableID)
	if errors.Is(err, repositories.ErrAwakeableNotFound) {
		return false
	}
	if err != nil {
		// Keep waiting on the known ID: a new one would leave the caller holding a dead ID.
		a.Log().Error("failed to load awakeable %s, waiting on it with a new deadline: %s", awakeableID, err)
		a.sleepOnWait(action.ExecID, awakeableID, action.Timeout)
		return true
	}

	a.Log().Info("reattaching wait step %s to existing awakeable %s (%s)", action.ExecID, awakeableID, awakeable.Status)
	switch awakeable.Status {
	case internalworkflow.AwakeablePending:
		var remaining time.Duration
		if awakeable.Timeout > 0 {
			remaining = max(time.Until(awakeable.DeadlineAt), time.Millisecond)
		}
		a.sleepOnWait(action.ExecID, awakeableID, remaining)
	case internalworkflow.AwakeableResolved:
		_ = a.handleMsgAwakeableResolved(messaging.NewAwakeableResolvedMessage(
			a.workflow.ID(), awakeableID, action.ExecID, action.ThreadID, awakeable.Result,
		))
	case internalworkflow.AwakeableTimedOut:
		_ = a.failTimedOutStep(action.ExecID)
	default:
		return false
	}
	return true
}

func (a *WorkflowHandler) sleepOnWait(execID workflow.ExecID, awakeableID string, timeout time.Duration) {
	a.workflow.SetState(internalworkflow.StateSleeping)
	a.persistWorkflowState()
	a.trackWait(execID, awakeableID, timeout)
}

// expireWait marks the awakeable of a timed out wait step. It returns false when the awakeable
// was resolved first: its result is on the way and the step must not fail. Steps that are not
// waits always expire.
func (a *WorkflowHandler) expireWait(execID string) bool {
	awakeableID, waiting := a.waits[execID]
	if !waiting {
		return true
	}
	err := a.awakeableRepo.Close(awakeableID, internalworkflow.AwakeableTimedOut)
	if errors.Is(err, repositories.ErrAwakeableNotFound) {
		return false
	}
	if err != nil {
		a.Log().Error("failed to mark awakeable %s as timed out: %s", awakeableID, err)
	}
	delete(a.waits, execID)
	return true
}

// closeAbandonedWaits closes what the steps of an interrupted loop were waiting on. The items that did not
// end start again and wait again, and nobody would take an answer to the old wait.
func (a *WorkflowHandler) closeAbandonedWaits() {
	for _, entry := range a.workflow.Journal().Entries() {
		execID := workflow.ExecID(entry.ExecID)
		step, exists := a.workflow.AuditLog().Get(entry.ExecID)
		if entry.Type != internalworkflow.JournalAwakeableCreated || !exists || step.Result != nil || a.workflow.IsCurrentExec(execID) {
			continue
		}
		id, _ := entry.Data["awakeableId"].(string)
		a.storeOrLog("end of an abandoned wait", func() error {
			err := a.awakeableRepo.Close(id, internalworkflow.AwakeableCancelled)
			if errors.Is(err, repositories.ErrAwakeableNotFound) {
				return nil // it ended before
			}
			return err
		})
	}
}

// cancelWaits closes the awakeables that a workflow which ended was waiting on, so they can no longer
// be resolved.
func (a *WorkflowHandler) cancelWaits() {
	for execID, awakeableID := range a.waits {
		err := a.awakeableRepo.Close(awakeableID, internalworkflow.AwakeableCancelled)
		if err != nil && !errors.Is(err, repositories.ErrAwakeableNotFound) {
			a.Log().Error("failed to cancel awakeable %s: %s", awakeableID, err)
		}
		delete(a.waits, execID)
	}
}

func (a *WorkflowHandler) handleMsgSleepWakeUp(msg messaging.Message) error {
	wakeUpMsg, ok := msg.Args.(messaging.SleepWakeUpMessage)
	if !ok {
		return nil
	}

	if a.isTerminalState() || !a.workflow.IsCurrentExec(wakeUpMsg.ExecID) {
		a.Log().Warning("ignoring sleep wake-up for exec %s of %s workflow %s", wakeUpMsg.ExecID, a.workflow.State(), a.workflow.ID())
		return nil
	}

	a.workflow.SetState(internalworkflow.StateRunning)
	a.workflow.SetResultFor(wakeUpMsg.ExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{
			"sleptFor": "completed",
		}),
	})
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalSleepCompleted,
		ThreadID: wakeUpMsg.ThreadID,
		ExecID:   wakeUpMsg.ExecID.String(),
	})
	action := a.workflow.Next(wakeUpMsg.ThreadID)
	// Stored together: a step that ended without its next one would not go on after a restart.
	a.persistJournal()
	a.advance(wakeUpMsg.ThreadID, action)
	return nil
}

func (a *WorkflowHandler) handleMsgAwakeableResolved(msg messaging.Message) error {
	resolvedMsg, ok := msg.Args.(messaging.AwakeableResolvedMessage)
	if !ok {
		return nil
	}

	if a.isTerminalState() {
		a.Log().Warning("ignoring awakeable resolved for %s workflow %s", a.workflow.State(), a.workflow.ID())
		return nil
	}
	if w, handled := a.takeAgentWait(resolvedMsg.ExecID, msg); handled {
		return nil
	} else if w != nil {
		a.finishWait(w, eventOutput(resolvedMsg.Data))
		return nil
	}
	// A reattach after restart may already have delivered this result, or the wait was of a loop that
	// started again.
	entry, found := a.workflow.AuditLog().Get(resolvedMsg.ExecID.String())
	if !found || entry.Result != nil || !a.workflow.IsCurrentExec(resolvedMsg.ExecID) {
		a.Log().Warning("ignoring duplicate awakeable resolved for exec %s", resolvedMsg.ExecID)
		return nil
	}
	a.cancelExecutionTimeout(resolvedMsg.ExecID)
	delete(a.waits, resolvedMsg.ExecID.String())

	a.workflow.SetState(internalworkflow.StateRunning)
	a.workflow.SetResultFor(resolvedMsg.ExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{
			"data":     resolvedMsg.Data,
			"timedOut": false,
		}),
	})
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalAwakeableResolved,
		ThreadID: resolvedMsg.ThreadID,
		ExecID:   resolvedMsg.ExecID.String(),
		Data:     map[string]any{"awakeableId": resolvedMsg.AwakeableID},
	})
	action := a.workflow.Next(resolvedMsg.ThreadID)
	a.persistJournal() // together, as in handleMsgSleepWakeUp
	a.advance(resolvedMsg.ThreadID, action)
	return nil
}

func (a *WorkflowHandler) notifyParentIfSubWorkflow() {
	var ref *internalworkflow.SubWorkflowRef
	err := a.waitForStorage(a.workflow.ID(), func() (err error) {
		ref, err = a.workflowRepository.FindSubWorkflowRef(a.workflow.ID().String())
		return err
	})
	if err != nil || ref == nil || ref.Async {
		return
	}
	parentHandlerName := actornames.WorkflowHandlerName(ref.ParentWorkflowID)
	subCompletedMsg := messaging.NewSubWorkflowCompletedMessage(
		ref.ParentWorkflowID,
		ref.ParentThreadID,
		ref.ParentExecID,
		a.workflow.ID(),
		a.workflow.State().String(),
		a.workflow.AggregatedOutputSnapshot(),
	)
	sendErr := a.Send(parentHandlerName, subCompletedMsg)
	if sendErr == nil {
		return
	}
	// After a failover the parent can run on another replica, or on none yet.
	childResultElsewhere(a, a.signalStore, subCompletedMsg.Args.(messaging.SubWorkflowCompletedMessage))
}

// --- Sub-workflows ---

// maxWaitingWorkflows bounds how many workflows may wait one for the other. Without it a workflow that
// starts itself and waits fills the database. A sub-workflow that nobody waits for does not count, so
// a workflow can still go on forever by starting its next round.
const maxWaitingWorkflows = 100

var errTooManyWaiting = fmt.Errorf("%d workflows already wait one for the other, the last one for this one: does a workflow start itself?", maxWaitingWorkflows)

func (a *WorkflowHandler) handleSystemSubWorkflow(action *workflowactions.RunFunctionAction) {
	schemaID, _ := action.Args["schemaId"].(string)
	input, _ := action.Args["input"].(map[string]any)
	async, _ := action.Args["async"].(bool)

	a.handleSubWorkflowAction(&workflowactions.RunSubWorkflowAction{
		ParentWorkflowID: a.workflow.ID(),
		ParentThreadID:   action.ThreadID,
		ParentExecID:     action.FunctionExecID,
		SchemaID:         schemaID,
		Input:            input,
		Async:            async,
	})
}

func (a *WorkflowHandler) handleSubWorkflowAction(action *workflowactions.RunSubWorkflowAction) {
	if childID, found := a.journaledSubWorkflowChild(action.ParentExecID); found {
		a.reattachSubWorkflow(action, childID)
		return
	}

	childWorkflowID := workflow.NewID()
	if refusal := newExecutionRefusal(a.graphService, action.SchemaID); refusal != nil {
		a.failSubWorkflowStep(action, childWorkflowID, refusal)
		return
	}
	if !action.Async && a.waitingAbove() >= maxWaitingWorkflows {
		a.failSubWorkflowStep(action, childWorkflowID, errTooManyWaiting)
		return
	}

	ref := &internalworkflow.SubWorkflowRef{
		ParentWorkflowID: action.ParentWorkflowID,
		ParentThreadID:   action.ParentThreadID,
		ParentExecID:     action.ParentExecID,
		ChildWorkflowID:  childWorkflowID,
		ChildSchemaID:    action.SchemaID,
		Async:            action.Async,
	}
	if err := a.store(func() error { return a.workflowRepository.SaveSubWorkflowRef(ref) }); err != nil {
		if errors.Is(err, errOwnedElsewhere) || errors.Is(err, errEngineStops) {
			a.leave(err)
		}
		a.Log().Error("failed to save sub-workflow ref: %s", err)
		a.failUndo(action.ParentExecID, "the sub-workflow could not be saved")
		return
	}

	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalSubWorkflowStarted,
		ThreadID: action.ParentThreadID,
		ExecID:   action.ParentExecID.String(),
		Data: map[string]any{
			"childWorkflowId": childWorkflowID.String(),
			"childSchemaId":   action.SchemaID,
			"async":           action.Async,
		},
	})
	// Persist the child id before spawning it, so a restart reattaches to this child
	// instead of spawning a second one.
	a.persistJournal()

	// Sub-workflows inherit the parent's environment so secret resolution stays consistent (ADR-0031).
	triggerMsg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(action.SchemaID, childWorkflowID, action.Input, a.workflow.Environment())
	if err := a.Send(actornames.WorkflowSupervisorName, triggerMsg); err != nil {
		a.Log().Error("failed to trigger sub-workflow: %s", err)
		a.failUndo(action.ParentExecID, "the sub-workflow could not be started")
		return
	}

	if action.Async {
		a.completeAsyncSubWorkflowStep(action, childWorkflowID)
	} else {
		a.sleepUntilChildEnds()
	}
}

// waitingAbove counts the workflows above this one that wait for it, one for the other, up to
// maxWaitingWorkflows.
func (a *WorkflowHandler) waitingAbove() int {
	id := a.workflow.ID()
	for count := 0; ; count++ {
		var ref *internalworkflow.SubWorkflowRef
		err := a.waitForStorage(a.workflow.ID(), func() (err error) {
			ref, err = a.startedBy(id)
			return err
		})
		if errors.Is(err, errEngineStops) {
			a.leave(err)
		}
		if err != nil {
			a.Log().Error("failed to load the workflows above %s: %s", a.workflow.ID(), err)
			return count
		}
		if ref == nil || ref.Async || count == maxWaitingWorkflows {
			return count
		}
		id = ref.ParentWorkflowID
	}
}

// sleepUntilChildEnds stores that the workflow waits for a sub-workflow. One that undoes its steps
// stays in its state.
func (a *WorkflowHandler) sleepUntilChildEnds() {
	if !a.workflow.Undoing() {
		a.workflow.SetState(internalworkflow.StateSleeping)
	}
	a.persistWorkflowState()
}

// completeAsyncSubWorkflowStep records an async sub-workflow step as triggered and moves the
// parent past it without waiting for the child.
func (a *WorkflowHandler) completeAsyncSubWorkflowStep(action *workflowactions.RunSubWorkflowAction, childID workflow.ID) {
	a.workflow.SetResultFor(action.ParentExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{
			"workflowId": childID.String(),
			"status":     "triggered",
			"output":     nil,
		}),
	})
	next := a.workflow.Next(action.ParentThreadID)
	a.persistJournal() // together, as in handleMsgSleepWakeUp
	a.advance(action.ParentThreadID, next)
}

// journaledSubWorkflowChild returns the child workflow already started for the current try of a
// sub-workflow step execution, if the journal recorded one.
func (a *WorkflowHandler) journaledSubWorkflowChild(parentExecID workflow.ExecID) (workflow.ID, bool) {
	execID := parentExecID.String()
	var child string
	for _, entry := range a.workflow.Journal().Entries() {
		if entry.ExecID != execID {
			continue
		}
		switch entry.Type {
		case internalworkflow.JournalSubWorkflowStarted:
			if child == "" {
				child, _ = entry.Data["childWorkflowId"].(string)
			}
		case internalworkflow.JournalStepRetrying, internalworkflow.JournalUndoRetrying:
			child = "" // each try starts its own
		}
	}
	return workflow.ID(child), child != ""
}

// waitsForChild reports whether a step still waits for this child: it was not told yet how the child
// ended, and did not start another one since.
func (a *WorkflowHandler) waitsForChild(parentExecID workflow.ExecID, childID workflow.ID) bool {
	if current, _ := a.journaledSubWorkflowChild(parentExecID); current != childID {
		return false
	}
	ended := false
	for _, entry := range a.workflow.Journal().Entries() {
		if entry.ExecID != parentExecID.String() {
			continue
		}
		switch entry.Type {
		case internalworkflow.JournalStepCompleted, internalworkflow.JournalStepFailed:
			ended = true
		case internalworkflow.JournalStepRetrying:
			ended = false
		}
	}
	return !ended
}

// reattachSubWorkflow resumes a sub-workflow step whose child was already started before a
// restart. A child that never got persisted is triggered again under the same id. An async step
// then completes as "triggered", as it does on a fresh run. For a sync step, a child that already
// finished delivers its result now, because its completion notice may have been lost while the
// parent was down, and a running child keeps the parent asleep.
func (a *WorkflowHandler) reattachSubWorkflow(action *workflowactions.RunSubWorkflowAction, childID workflow.ID) {
	a.Log().Info("reattaching sub-workflow step %s to existing child %s", action.ParentExecID, childID)

	var child *internalworkflow.Workflow
	err := a.waitForStorage(a.workflow.ID(), func() (err error) {
		child, err = a.workflowRepository.Get(childID.String())
		return err
	})
	switch {
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		if refusal := newExecutionRefusal(a.graphService, action.SchemaID); refusal != nil {
			a.failSubWorkflowStep(action, childID, refusal)
			return
		}
		triggerMsg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(action.SchemaID, childID, action.Input, a.workflow.Environment())
		if sendErr := a.Send(actornames.WorkflowSupervisorName, triggerMsg); sendErr != nil {
			a.Log().Error("failed to re-trigger sub-workflow %s: %s", childID, sendErr)
			a.failUndo(action.ParentExecID, "the sub-workflow could not be started")
			return
		}
		child = nil
	case err != nil || child == nil:
		// Retriggering on a transient read error could start the child twice; fail the step instead.
		a.Log().Error("failed to load sub-workflow %s: %v", childID, err)
		a.failSubWorkflowStep(action, childID, err)
		return
	}

	if action.Async {
		a.completeAsyncSubWorkflowStep(action, childID)
		return
	}
	if child != nil && isFinalWorkflowState(child.State()) {
		completed := messaging.NewSubWorkflowCompletedMessage(
			action.ParentWorkflowID,
			action.ParentThreadID,
			action.ParentExecID,
			childID,
			child.State().String(),
			child.AggregatedOutputSnapshot(),
		)
		if a.workflow.Undoing() {
			a.handleMsgWhileUndoing(completed)
			return
		}
		_ = a.handleMsgSubWorkflowCompleted(completed)
		return
	}
	a.sleepUntilChildEnds()
}

func (a *WorkflowHandler) failSubWorkflowStep(action *workflowactions.RunSubWorkflowAction, childID workflow.ID, cause error) {
	if cause == nil {
		cause = fmt.Errorf("sub-workflow %s not found", childID)
	}
	if a.workflow.Undoing() {
		a.failUndo(action.ParentExecID, fmt.Sprintf("start sub-workflow: %s", cause))
		return
	}
	a.workflow.SetResultFor(action.ParentExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{
			"workflowId": childID.String(),
			"error":      fmt.Sprintf("start sub-workflow: %s", cause),
		}),
	})
	a.goOnAfterFailure(action.ParentThreadID, action.ParentExecID)
}

// goOnAfterFailure tries a failed step again, follows its error edge or ends the workflow.
func (a *WorkflowHandler) goOnAfterFailure(threadID uint16, execID workflow.ExecID) {
	a.logStepFailure(execID)
	action := a.workflow.HandleNodeFailure(threadID, execID)
	if action == nil {
		a.completeWithStepError(execID)
		return
	}
	a.persistJournal()
	a.handleWorkflowAction(action)
}

func isFinalWorkflowState(state internalworkflow.State) bool {
	switch state {
	case internalworkflow.StateFinished, internalworkflow.StateError, internalworkflow.StateCancelled:
		return true
	default:
		return false
	}
}

// --- ForEach ---

// handleSystemForEach intercepts a system/foreach RunFunctionAction and starts
// the iteration loop.  Empty collections complete immediately via the "done" edge.
func (a *WorkflowHandler) handleSystemForEach(action *workflowactions.RunFunctionAction) {
	// Extract items — accept both []any (JSON) and any typed slice.
	items := toAnySlice(action.Args["items"])
	if len(items) == 0 {
		a.completeForEachImmediate(action, nil)
		return
	}

	batchSize := toPositiveInt(action.Args["batchSize"], 1)
	concurrency := toPositiveInt(action.Args["concurrency"], 1)

	// Resolve the foreach node ID from the audit log.
	auditEntry, exists := a.workflow.AuditLog().Get(action.FunctionExecID.String())
	if !exists {
		a.Log().Error("foreach: audit entry not found for exec %s", action.FunctionExecID)
		a.completeWithError("", "a foreach step was not found in the execution")
		return
	}
	nodeID := auditEntry.FunctionNodeID

	state := internalworkflow.NewForEachState(
		action.FunctionExecID,
		action.ThreadID,
		nodeID,
		items,
		batchSize,
		concurrency,
	)
	a.forEachStates[action.FunctionExecID.String()] = state

	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalForEachStarted,
		ThreadID: action.ThreadID,
		ExecID:   action.FunctionExecID.String(),
		Data: map[string]any{
			"totalItems":  len(items),
			"batchSize":   batchSize,
			"concurrency": concurrency,
		},
	})

	a.workflow.SetState(internalworkflow.StateRunning)
	if state.Restore(a.workflow.FinishedIterations(action.FunctionExecID)) {
		a.completeForEach(state)
		return
	}
	// Spawn the initial batch(es) up to the configured concurrency.
	a.spawnForEachBatches(state, state.FirstBatches()...)
}

// spawnForEachBatches starts iterations. All are stored together before the first step of any runs.
func (a *WorkflowHandler) spawnForEachBatches(state *internalworkflow.ForEachState, batchIndexes ...int) {
	starts := make([]*workflowactions.RunFunctionAction, 0, len(batchIndexes))
	for _, index := range batchIndexes {
		start, err := a.startForEachBatch(state, index)
		if err != nil {
			a.completeWithError(state.NodeID, fmt.Sprintf("iteration %d of the loop cannot start: %s", index, err))
			return
		}
		starts = append(starts, start)
	}
	a.persistJournal()
	for _, start := range starts {
		if !isHandlerFunction(start.FunctionID) {
			a.handleWorkflowRunFunctionAction(start)
			continue
		}
		// A step of the handler can end at once, and with it the iteration, the loop or the workflow, while
		// this still starts the others. So it runs in a message of its own.
		if err := a.Send(a.PID(), startStepMsg{action: start}); err != nil {
			a.Log().Error("foreach: failed to start an iteration: %s", err)
		}
	}
}

// startForEachBatch creates a new iteration thread for batch at batchIndex and returns its first step.
func (a *WorkflowHandler) startForEachBatch(state *internalworkflow.ForEachState, batchIndex int) (*workflowactions.RunFunctionAction, error) {
	batch := state.GetBatch(batchIndex)
	isLast := batchIndex == state.TotalBatches-1

	var iterInput map[string]any
	if state.BatchSize == 1 && len(batch) == 1 {
		iterInput = map[string]any{
			"item":   batch[0],
			"index":  batchIndex,
			"total":  len(state.Items),
			"isLast": isLast,
		}
	} else {
		iterInput = map[string]any{
			"batch":  batch,
			"index":  batchIndex,
			"total":  len(state.Items),
			"isLast": isLast,
		}
	}

	runAction, iterThreadID, err := a.workflow.StartForEachIteration(state.ExecID, batchIndex, state.NodeID, iterInput)
	if err != nil {
		return nil, err
	}

	state.StartBatch(iterThreadID, batchIndex)
	a.iterThreadToForEach[iterThreadID] = state.ExecID.String()
	return runAction, nil
}

func (a *WorkflowHandler) handleStartStep(msg startStepMsg) {
	if a.leaving || a.isTerminalState() {
		return
	}
	if a.workflow.Undoing() {
		a.failUndo(msg.action.FunctionExecID, "the workflow failed before the step began")
		return
	}
	a.handleWorkflowRunFunctionAction(msg.action)
}

// handleForEachIterationComplete is called when Next() returns Noop for a thread.
// It checks whether the thread belongs to a ForEach iteration; if so it records
// the completion and either spawns the next batch or finalises the loop.
// Returns true if the thread was a foreach iteration (caller should skip the
// normal checkWorkflowCompletion path).
func (a *WorkflowHandler) handleForEachIterationComplete(threadID uint16) bool {
	forEachExecIDStr, isForEach := a.iterThreadToForEach[threadID]
	if !isForEach {
		return false
	}
	delete(a.iterThreadToForEach, threadID)

	state, exists := a.forEachStates[forEachExecIDStr]
	if !exists {
		return true
	}

	iterResult := a.workflow.EndForEachIteration(threadID)
	nextBatch, allDone := state.RecordCompletion(threadID, iterResult)

	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalForEachIterationCompleted,
		ThreadID: threadID,
		ExecID:   forEachExecIDStr,
		Data:     map[string]any{"batchesCompleted": state.Completed},
	})
	switch {
	case allDone:
		a.completeForEach(state)
	case nextBatch >= 0:
		a.spawnForEachBatches(state, nextBatch)
	default:
		a.persistJournal()
	}
	return true
}

// completeForEach ends a loop whose iterations all ended and goes on with the step after it.
func (a *WorkflowHandler) completeForEach(state *internalworkflow.ForEachState) {
	delete(a.forEachStates, state.ExecID.String())
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalForEachCompleted,
		ThreadID: state.ThreadID,
		ExecID:   state.ExecID.String(),
		Data:     map[string]any{"totalBatches": state.TotalBatches},
	})

	a.workflow.CompleteForEach(state.ExecID, state.Results)
	action := a.workflow.Next(state.ThreadID)
	// Stored together: a completed loop without its next step would not advance after a restart.
	a.persistJournal()
	a.advance(state.ThreadID, action)
}

// completeForEachImmediate handles the empty-items case by immediately setting
// the foreach result to empty and following the "done" edge.
func (a *WorkflowHandler) completeForEachImmediate(action *workflowactions.RunFunctionAction, items []any) {
	a.workflow.CompleteForEach(action.FunctionExecID, items)
	nextAction := a.workflow.Next(action.ThreadID)
	a.persistJournal()
	a.advance(action.ThreadID, nextAction)
}

// toAnySlice coerces value to []any.  It handles the common cases produced by
// JSON deserialisation (already []any) and typed slices passed programmatically.
func toAnySlice(value any) []any {
	if value == nil {
		return nil
	}
	if s, ok := value.([]any); ok {
		return s
	}
	// Fallback: unsupported type — return nil so the handler treats it as empty.
	return nil
}

// toPositiveInt coerces value to a positive int, returning fallback when
// the value is absent, zero, or cannot be converted.
func toPositiveInt(value any, fallback int) int {
	if value == nil {
		return fallback
	}
	var n int
	switch v := value.(type) {
	case int:
		n = v
	case int64:
		n = int(v)
	case float64:
		n = int(v)
	default:
		return fallback
	}
	if n < 1 {
		return fallback
	}
	return n
}

func (a *WorkflowHandler) handleMsgSubWorkflowCompleted(msg messaging.Message) error {
	completedMsg, ok := msg.Args.(messaging.SubWorkflowCompletedMessage)
	if !ok {
		return nil
	}

	if a.workflow.State() == internalworkflow.StateCancelled {
		a.Log().Warning("ignoring sub-workflow completed for cancelled workflow %s", a.workflow.ID())
		return nil
	}
	if w, handled := a.takeAgentWait(completedMsg.ParentExecID, msg); handled {
		return nil
	} else if w != nil {
		a.finishWait(w, a.childOutput(w, completedMsg.ChildFinalState, completedMsg.ChildOutput))
		return nil
	}
	// A reattach after restart may already have delivered this child's result.
	if !a.waitsForChild(completedMsg.ParentExecID, completedMsg.ChildWorkflowID) {
		a.Log().Warning("ignoring duplicate sub-workflow completed for exec %s", completedMsg.ParentExecID)
		return nil
	}

	a.workflow.SetState(internalworkflow.StateRunning)

	result := subWorkflowResult(completedMsg)
	a.workflow.SetResultFor(completedMsg.ParentExecID, result)
	a.journalSubWorkflowEnd(completedMsg)
	if result.Output.Status != workflow.FunctionSuccess {
		a.goOnAfterFailure(completedMsg.ParentThreadID, completedMsg.ParentExecID)
		return nil
	}
	action := a.workflow.Next(completedMsg.ParentThreadID)
	a.persistJournal() // together, as in handleMsgSleepWakeUp
	a.advance(completedMsg.ParentThreadID, action)
	return nil
}

// subWorkflowResult is the result of a step that ran a sub-workflow.
func subWorkflowResult(msg messaging.SubWorkflowCompletedMessage) *workflow.FunctionResult {
	data := map[string]any{
		"workflowId": msg.ChildWorkflowID.String(),
		"status":     msg.ChildFinalState,
		"output":     msg.ChildOutput,
	}
	status := workflow.FunctionSuccess
	if msg.ChildFinalState != internalworkflow.StateFinished.String() {
		status = workflow.FunctionError
		data["error"] = fmt.Sprintf("sub-workflow %s ended in state %s", msg.ChildWorkflowID, msg.ChildFinalState)
	}
	return &workflow.FunctionResult{Output: workflow.FunctionOutput{Status: status, Data: data}}
}

func (a *WorkflowHandler) journalSubWorkflowEnd(msg messaging.SubWorkflowCompletedMessage) {
	a.workflow.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalSubWorkflowCompleted,
		ThreadID: msg.ParentThreadID,
		ExecID:   msg.ParentExecID.String(),
		Data: map[string]any{
			"childWorkflowId": msg.ChildWorkflowID.String(),
			"childFinalState": msg.ChildFinalState,
		},
	})
}

package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/concurrency"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowFuncFactory redefines a WorkflowFunc worker actor factory type for better readability
type WorkflowFuncFactory ActorFactory[*WorkflowFunc]

// NewWorkflowFuncFactory creates a dependency injection factory of WorkflowFunc worker actor
func NewWorkflowFuncFactory(packageRegistry packages.Registry, concurrencyMgr *concurrency.Manager, rateLimiter *concurrency.RateLimiter, fuseMetrics *metrics.FuseMetrics, tracingProvider *tracing.Provider) *WorkflowFuncFactory {
	return &WorkflowFuncFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowFunc{
				packageRegistry:    packageRegistry,
				concurrencyManager: concurrencyMgr,
				rateLimiter:        rateLimiter,
				fuseMetrics:        fuseMetrics,
				tracingProvider:    tracingProvider,
			}
		},
	}
}

// WorkflowFunc defines a WorkflowFunc worker actor - used as a worker actor in WorkflowFuncPool actor for processing
//
//	workflow Functions execution
type WorkflowFunc struct {
	act.Actor

	packageRegistry    packages.Registry
	concurrencyManager *concurrency.Manager
	rateLimiter        *concurrency.RateLimiter
	fuseMetrics        *metrics.FuseMetrics
	tracingProvider    *tracing.Provider
}

// Init called when a WorkflowFunc worker actor is being initialized
func (a *WorkflowFunc) Init(_ ...any) error {
	a.Log().Debug("starting process %s", a.PID())

	return nil
}

// HandleMessage handles messages sent to a WorkflowFunc worker actor
func (a *WorkflowFunc) HandleMessage(from gen.PID, message any) error {
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return nil
	}
	a.Log().Debug("got message from %s - %s", from, msg.Type)

	if msg.Type != messaging.ExecuteFunction {
		a.Log().Error("message from %s is not a messaging.ExecuteFunction; got %s", from, msg.Type)
		return nil
	}
	msgPayload, err := msg.ExecuteFunctionMessage()
	if err != nil {
		a.Log().Error("failed to get execute function message: %s", err)
		return nil
	}
	pkg, err := a.packageRegistry.Get(msgPayload.PackageID)
	if err != nil {
		a.Log().Error("LoadedPackage %s is not registered", msgPayload.PackageID)
		if !errors.Is(err, repositories.ErrPackageNotFound) {
			return nil
		}
		// The package was deleted after this step was sent here. Without an answer the workflow would
		// wait for it forever.
		return a.Send(actornames.WorkflowHandlerName(msgPayload.WorkflowID), messaging.NewFunctionResultMessage(
			msgPayload.WorkflowID, msgPayload.ThreadID, msgPayload.ExecID, workflow.FunctionResult{Output: workflow.FunctionOutput{
				Status: workflow.FunctionError,
				Data:   map[string]any{"error": fmt.Sprintf("package %s does not exist", msgPayload.PackageID)},
			}}))
	}

	// Restore parent trace context and create a child span for this node execution.
	parentCtx := a.tracingProvider.ExtractCarrier(context.Background(), msg.TraceCarrier)
	nodeCtx, nodeSpan := a.tracingProvider.StartSpan(parentCtx, "node.execute",
		attribute.String("workflow.id", msgPayload.WorkflowID.String()),
		attribute.String("node.exec_id", msgPayload.ExecID.String()),
		attribute.String("node.function_id", msgPayload.FunctionID),
		attribute.String("node.package_id", msgPayload.PackageID),
	)
	nodeCtx = spend.WithRun(nodeCtx, spend.Run{
		WorkflowID: msgPayload.WorkflowID.String(),
		SchemaID:   msgPayload.SchemaID,
		Limits:     spend.LimitsFrom(msgPayload.SpendLimit),
	})
	startTime := time.Now()

	// Acquire concurrency slot if configured
	metadata, _ := pkg.GetFunctionMetadata(msgPayload.FunctionID)
	functionID := fmt.Sprintf("%s/%s", msgPayload.PackageID, msgPayload.FunctionID)
	if metadata != nil && metadata.Concurrency != nil {
		release := a.concurrencyManager.AcquireFunction(functionID, metadata.Concurrency.Limit)
		defer release()
	}

	// Apply rate limiting if configured
	if metadata != nil && metadata.RateLimit != nil {
		if rlErr := a.rateLimiter.Acquire(functionID, *metadata.RateLimit, ""); rlErr != nil {
			// Rate limit exceeded with reject strategy
			nodeSpan.SetStatus(codes.Error, "rate limit exceeded")
			nodeSpan.RecordError(rlErr)
			nodeSpan.End()
			a.recordNodeDuration(msgPayload.FunctionID, "error", startTime)
			rlResult := workflow.FunctionResult{
				Output: workflow.FunctionOutput{
					Status: workflow.FunctionError,
					Data:   map[string]any{"error": rlErr.Error()},
				},
			}
			resultMsg := messaging.NewFunctionResultMessage(msgPayload.WorkflowID, msgPayload.ThreadID, msgPayload.ExecID, rlResult)
			return a.Send(actornames.WorkflowHandlerName(msgPayload.WorkflowID), resultMsg)
		}
	}

	input, err := workflow.NewFunctionInputWith(msgPayload.Input)
	if err != nil {
		a.Log().Error("failed to create function input: %s", err)
		nodeSpan.RecordError(err)
		nodeSpan.SetStatus(codes.Error, "failed to build function input")
		nodeSpan.End()
		a.recordNodeDuration(msgPayload.FunctionID, "error", startTime)
		return nil
	}

	execInfo := workflow.NewExecutionInfo(msgPayload.WorkflowID, msgPayload.ExecID, msgPayload.Environment, input).WithContext(nodeCtx)
	execInfo.SchemaID = msgPayload.SchemaID
	execInfo.Retry, execInfo.AgentTool, execInfo.StepKey = msgPayload.Retry, msgPayload.AgentTool, msgPayload.StepKey
	result, err := pkg.ExecuteFunction(a, msgPayload.FunctionID, execInfo)
	if err != nil {
		if result.Output.Status != workflow.FunctionError {
			// The text of the error can quote the input. It goes to the result, which the execution trace has.
			a.Log().Error("function %s failed for workflow %s, exec %s", functionID, msgPayload.WorkflowID, msgPayload.ExecID)
			result = workflow.FunctionResult{
				Output: workflow.FunctionOutput{
					Status: workflow.FunctionError,
					Data:   map[string]any{"error": err.Error()},
				},
			}
		} else {
			a.Log().Warning("function %s returned non-nil error with FunctionError result; delivering result to workflow", functionID)
		}
	}

	// Close node span and record metrics.
	status := "success"
	if result.Output.Status == workflow.FunctionError {
		status = "error"
		nodeSpan.SetStatus(codes.Error, "function returned error status")
		nodeSpan.AddEvent("node.error", trace.WithAttributes(
			attribute.String("node.function_id", msgPayload.FunctionID),
		))
	} else {
		nodeSpan.SetStatus(codes.Ok, "")
	}
	nodeSpan.End()
	a.recordNodeDuration(msgPayload.FunctionID, status, startTime)

	resultMsg := messaging.NewFunctionResultMessage(msgPayload.WorkflowID, msgPayload.ThreadID, msgPayload.ExecID, result)
	err = a.Send(actornames.WorkflowHandlerName(msgPayload.WorkflowID), resultMsg)
	if err != nil {
		return err
	}

	return nil
}

func (a *WorkflowFunc) recordNodeDuration(functionID, status string, start time.Time) {
	a.fuseMetrics.NodeExecDuration.WithLabelValues(functionID, status).Observe(time.Since(start).Seconds())
}

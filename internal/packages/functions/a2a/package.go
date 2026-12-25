// Package a2a calls agents that speak the Agent2Agent protocol, so a workflow can hand work to an
// agent that runs somewhere else (ADR-0063). The protocol itself comes from a2aproject/a2a-go.
package a2a

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// PackageID is the id of the a2a package
	PackageID = "fuse/pkg/a2a"
	// SendFunctionID is the id of the function that sends a message to an agent
	SendFunctionID = "send"
	// GetTaskFunctionID is the id of the function that reads a task of an agent
	GetTaskFunctionID = "get-task"
	// CancelTaskFunctionID is the id of the function that cancels a task of an agent
	CancelTaskFunctionID = "cancel-task"

	defaultTimeout   = 5 * time.Minute
	defaultPollEvery = time.Second
	pollSlowdown     = 10
)

// Options configure the package. The zero value only reaches public addresses.
type Options struct {
	// AllowedPrivateNetworks are the non-public networks a node may connect to.
	AllowedPrivateNetworks []netip.Prefix
	// PollEvery is the first wait between two checks of a task. It grows up to ten times.
	PollEvery time.Duration
}

type a2aPkg struct{ Options }

// New creates the a2a package
func New(opts Options) *workflow.Package {
	if opts.PollEvery <= 0 {
		opts.PollEvery = defaultPollEvery
	}
	p := &a2aPkg{Options: opts}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(SendFunctionID, sendMetadata(), p.async(p.send)),
		workflow.NewFunction(GetTaskFunctionID, taskMetadata(), p.async(p.getTask)),
		workflow.NewFunction(CancelTaskFunctionID, taskMetadata(), p.async(p.cancelTask)),
	)
}

type agentCall func(context.Context, *workflow.ExecutionInfo, *agent) (map[string]any, error)

// async runs call outside the workflow's worker, since an agent can take minutes, and delivers the
// result through Finish. A failure keeps the output it has, so the task id is not lost.
func (p *a2aPkg) async(call agentCall) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		conn, err := connectionFrom(execInfo.Input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeout(execInfo.Context(), conn.timeout)
			defer cancel()
			out, err := p.run(ctx, execInfo, conn, call)
			if err == nil {
				execInfo.Finish(workflow.NewFunctionSuccessOutput(out))
				return
			}
			if ctx.Err() != nil {
				err = fmt.Errorf("%w (%s)", ErrTimeout, conn.timeout)
			}
			if out == nil {
				out = map[string]any{}
			}
			out["error"] = err.Error()
			execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, out))
		})
		return workflow.NewFunctionResultAsync(), nil
	}
}

// run connects to the agent and makes the call. It turns a panic into an error, because it runs in
// its own goroutine, where a panic would stop the engine.
func (p *a2aPkg) run(
	ctx context.Context, execInfo *workflow.ExecutionInfo, conn connection, call agentCall,
) (out map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("a2a call failed: %v", r)
		}
	}()
	remote, err := p.connect(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer remote.close()
	return call(ctx, execInfo, remote)
}

// ErrTimeout is returned when the agent does not finish within the timeout input
var ErrTimeout = errors.New("the agent did not finish within the timeout")

func connectionParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{
			Name: "url", Type: "string", Required: true,
			Description: "Address of the agent, e.g. https://agent.example.com, or the full URL of its agent card",
		},
		{
			Name: "token", Type: "string",
			Description: "Bearer token sent to the agent. Map it from a credential",
		},
		{
			Name: "headers", Type: "map",
			Description: "Extra HTTP headers sent to the agent, such as an API key",
		},
		{
			Name: "timeout", Type: "int", Default: int(defaultTimeout / time.Second),
			Description: "Seconds to wait for the agent",
		},
	}
}

func sendMetadata() workflow.FunctionMetadata {
	return metadata(append(connectionParameters(),
		workflow.ParameterSchema{Name: "message", Type: "string", Description: "Text for the agent. Required unless data is given"},
		workflow.ParameterSchema{Name: "data", Type: "map", Description: "Structured data for the agent"},
		workflow.ParameterSchema{Name: "contextId", Type: "string", Description: "Conversation to continue, from an earlier call"},
		workflow.ParameterSchema{Name: "taskId", Type: "string", Description: "Task to answer, when an earlier call returned state input-required"},
		workflow.ParameterSchema{Name: "wait", Type: "bool", Default: true, Description: "Wait for the task to end. When false, returns at once with the taskId"},
	))
}

func taskMetadata() workflow.FunctionMetadata {
	return metadata(append(connectionParameters(),
		workflow.ParameterSchema{Name: "taskId", Type: "string", Required: true, Description: "Id of the task, as returned by send"},
	))
}

func metadata(params []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "taskId", Type: "string", Description: "Id of the task. Empty when the agent answered without one"},
				{Name: "contextId", Type: "string", Description: "Id of the conversation, to send with the next message"},
				{Name: "state", Type: "string", Description: "submitted, working, completed, failed, canceled, rejected, input-required or auth-required"},
				{Name: "text", Type: "string", Description: "Text of the answer, or what the agent says about its state"},
				{Name: "data", Type: "[]any", Description: "Structured data of the answer"},
				{Name: "files", Type: "[]any", Description: "Files of the answer: name, mediaType, and url or content in base64"},
				{Name: "truncated", Type: "bool", Description: "True when the answer was larger than 1 MiB and part of it was left out"},
			},
			Edges: []workflow.OutputEdgeMetadata{},
		},
	}
}

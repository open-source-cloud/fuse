package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// The fields after workflowId are the body of the REST call (ADR-0080).
type (
	replayInput struct {
		FromNode       string         `json:"fromNode,omitempty" jsonschema:"the step to start from; the trigger when left out"`
		FromFailed     bool           `json:"fromFailed,omitempty" jsonschema:"start from the steps that failed; not together with fromNode or input"`
		Input          map[string]any `json:"input,omitempty" jsonschema:"fields to replace in the input of the step it starts from; the others stay"`
		KeepResults    []string       `json:"keepResults,omitempty" jsonschema:"steps after the start that keep their saved result instead of running again, for example one that sends an e-mail"`
		Version        string         `json:"version,omitempty" jsonschema:"the schema version to run on: active (the one in use, when left out), original (the one the run used) or a number"`
		DryRun         bool           `json:"dryRun,omitempty" jsonschema:"answer with what would run and start nothing"`
		IdempotencyKey string         `json:"idempotencyKey,omitempty" jsonschema:"a repeated call with the same key starts nothing new"`
	}
	replayWorkflowInput struct {
		WorkflowID string `json:"workflowId" jsonschema:"the ended run to replay, from list_workflows"`
		replayInput
	}
	replayWorkflowsInput struct {
		SchemaID    string   `json:"schemaId" jsonschema:"the workflow schema whose runs are replayed"`
		WorkflowIDs []string `json:"workflowIds,omitempty" jsonschema:"the runs to replay; not together with status, from or to"`
		Status      string   `json:"status,omitempty" jsonschema:"only runs that ended this way; any of them when left out"`
		From        string   `json:"from,omitempty" jsonschema:"only runs created at or after this RFC 3339 time, for example 2026-01-31T00:00:00Z"`
		To          string   `json:"to,omitempty" jsonschema:"only runs created at or before this RFC 3339 time"`
		replayInput
	}
	replayBatchRef struct {
		BatchID string `json:"batchId" jsonschema:"the batch id returned by replay_workflows"`
	}
	getReplayBatchInput struct {
		replayBatchRef
		After int64 `json:"after,omitempty" jsonschema:"nextAfter of the page before, to read the next 100 runs"`
	}
)

// replayWorkflowsInputSchema is the inferred input schema with the states a run can end in.
func replayWorkflowsInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[replayWorkflowsInput](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: replay_workflows input schema: %v", err)) // fixed Go type: only a programming error gets here
	}
	schema.Properties["status"].Enum = []any{
		workflow.StateFinished.String(), workflow.StateError.String(), workflow.StateCancelled.String(),
	}
	return schema
}

// registerReplays adds the tools that run ended workflows again from a chosen step.
func (t *tools) registerReplays(s *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "replay_workflow",
		Description: "Run an ended workflow run again as a new run, from a chosen step. Steps before it do not run: their saved " +
			"results are used. The start and the steps after it repeat what they did, such as sending a message, unless " +
			"keepResults names them. Call it with dryRun first and read run, the list of steps that would run.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in replayWorkflowInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/workflows/"+url.PathEscape(in.WorkflowID)+"/replay", in.replayInput)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "replay_workflows",
		Description: "Replay many ended runs of one workflow schema, chosen by state and creation time or by id, with the options of " +
			"replay_workflow. Every run repeats the effects of the steps that run again. Call it with dryRun first: it answers how " +
			"many runs were selected. Follow the batch with get_replay_batch.",
		InputSchema: replayWorkflowsInputSchema(),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in replayWorkflowsInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/replays", in)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_replay_batch",
		Description: "Get a batch of replays: how many runs are in each state, and up to 100 of them with the reason when one was skipped.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in getReplayBatchInput) (*mcp.CallToolResult, any, error) {
		path := "/v1/replays/" + url.PathEscape(in.BatchID)
		if in.After > 0 {
			path += "?after=" + strconv.FormatInt(in.After, 10)
		}
		return t.call(ctx, req, http.MethodGet, path, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_replay_batch",
		Description: "Stop a batch from starting more replays. The ones that already run go on: stop them with cancel_workflow.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in replayBatchRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/replays/"+url.PathEscape(in.BatchID)+"/cancel", nil)
	})
}

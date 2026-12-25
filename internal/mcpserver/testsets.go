package mcpserver

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/testset"
)

type (
	testSetRef struct {
		TestSetID string `json:"testSetId" jsonschema:"the test set id"`
	}
	testRunRef struct {
		RunID string `json:"runId" jsonschema:"the id run_test_set returned"`
	}
	saveTestSetInput struct {
		TestSetID string `json:"testSetId" jsonschema:"the id to save with: letters, digits, dots, dashes and underscores"`
		testSetFields
	}
	// testSetFields is the body of PUT /v1/test-sets/{id}.
	testSetFields struct {
		Name     string          `json:"name,omitempty" jsonschema:"a name for people"`
		SchemaID string          `json:"schemaId" jsonschema:"the workflow schema to test"`
		Step     string          `json:"step,omitempty" jsonschema:"the node id of the step to test. Without it the whole workflow runs"`
		Checks   []testset.Check `json:"checks" jsonschema:"what to compare. kind is label (counts false positives and false negatives per label), equals, number (with a tolerance) or contains. field is a path in the output of the step, such as output.label. Without step, it starts with a node id, such as sort.output.label"`
		Mocks    testset.Mocks   `json:"mocks,omitempty" jsonschema:"by node id, the output a step gives instead of running. Steps with effects never run in a test"`
	}
	saveTestExamplesInput struct {
		TestSetID string            `json:"testSetId" jsonschema:"the test set id"`
		Examples  []testset.Example `json:"examples" jsonschema:"up to 500 examples. input has the inputs of the step by name, or the trigger input of the workflow. expected has the right value of each check by check name; null for a label check means no label"`
	}
	runTestSetInput struct {
		TestSetID string `json:"testSetId" jsonschema:"the test set id"`
		testRunFields
	}
	// testRunFields is testset.RunRequest with descriptions.
	testRunFields struct {
		Name        string             `json:"name,omitempty" jsonschema:"what this run tries, such as shorter prompt"`
		Version     int                `json:"version,omitempty" jsonschema:"the workflow version to run. Without it, the active one"`
		Overrides   []testset.Override `json:"overrides,omitempty" jsonschema:"inputs to replace in this run only, such as the prompt or the model of a step"`
		Environment string             `json:"environment,omitempty" jsonschema:"the environment whose credentials to use"`
		Concurrency int                `json:"concurrency,omitempty" jsonschema:"how many examples run at the same time, 1 to 20. Without it, 4"`
	}
	listTestResultsInput struct {
		RunID  string `json:"runId" jsonschema:"the id run_test_set returned"`
		Status string `json:"status,omitempty" jsonschema:"only the examples with this status: pending, passed, failed or error"`
		Offset int    `json:"offset,omitempty" jsonschema:"how many to skip"`
		Limit  int    `json:"limit,omitempty" jsonschema:"how many to return, 1 to 200. Without it, 50"`
	}
	compareTestRunsInput struct {
		BaseRunID      string `json:"baseRunId" jsonschema:"the run to compare with, usually of the workflow as it is today"`
		CandidateRunID string `json:"candidateRunId" jsonschema:"the run of the change"`
	}
)

// registerTestSets adds the tools that score AI steps on saved examples (ADR-0083).
func (t *tools) registerTestSets(s *mcp.Server) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: ptr(false)}
	replaces := &mcp.ToolAnnotations{IdempotentHint: true, OpenWorldHint: ptr(false)}
	setPath := func(id string) string { return "/v1/test-sets/" + url.PathEscape(id) }
	runPath := func(id string) string { return "/v1/test-runs/" + url.PathEscape(id) }

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_test_sets",
		Description: "List the test sets: saved examples with the expected answers of an AI step or a workflow.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/test-sets", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_test_set",
		Description: "Get what a test set tests, its checks and its mocks.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in testSetRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, setPath(in.TestSetID), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "save_test_set",
		Description: "Create or replace a test set: the step or workflow to test and the checks that score it. Its examples stay.",
		Annotations: replaces,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in saveTestSetInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPut, setPath(in.TestSetID), in.testSetFields)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "save_test_examples",
		Description: "Add examples to a test set, or replace the ones with the same id.",
		Annotations: replaces,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in saveTestExamplesInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPut, setPath(in.TestSetID)+"/examples", handlers.TestExamplesRequest{Examples: in.Examples})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "run_test_set",
		Description: "Run every example of a test set in the background and score the answers. It calls the models for real, " +
			"which costs money, but no step that sends or changes something. Follow it with get_test_run.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in runTestSetInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, setPath(in.TestSetID)+"/runs", in.testRunFields)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_test_runs",
		Description: "List the runs of a test set, newest first.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in testSetRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, setPath(in.TestSetID)+"/runs", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_test_run",
		Description: "Get the state of a test run and its score: pass rate, false positives and false negatives per label, tokens and cost.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in testRunRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, runPath(in.RunID), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_test_results",
		Description: "List the answer and the expected value of each example of a test run. Use status failed to see what went wrong.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in listTestResultsInput) (*mcp.CallToolResult, any, error) {
		query := url.Values{}
		if in.Status != "" {
			query.Set("status", in.Status)
		}
		if in.Offset != 0 {
			query.Set("offset", strconv.Itoa(in.Offset))
		}
		if in.Limit != 0 {
			query.Set("limit", strconv.Itoa(in.Limit))
		}
		path := runPath(in.RunID) + "/results"
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
		return t.call(ctx, req, http.MethodGet, path, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_test_run",
		Description: "Stop a test run. The examples already tried keep their results.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in testRunRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, runPath(in.RunID)+"/cancel", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "compare_test_runs",
		Description: "Score two runs of a test set on the examples both tried, and list the examples the candidate fixed and broke.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in compareTestRunsInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, runPath(in.BaseRunID)+"/compare/"+url.PathEscape(in.CandidateRunID), nil)
	})
}

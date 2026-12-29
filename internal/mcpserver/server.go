// Package mcpserver exposes the engine as an MCP server (#105) so AI agents can operate it.
//
// Every tool is a thin call into the engine's own HTTP API, made in process with the caller's
// Authorization header. Validation, API key scopes, idempotency and error codes therefore stay
// exactly as in the REST API, and tool inputs reuse the API's DTOs.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

const serverName = "fuse"

// NewHandler returns the streamable HTTP handler for the MCP endpoint. api is the engine's HTTP
// router; tool calls are served by it. The server is stateless, so any replica can answer any
// request.
//
// keysRequired tells that every call needs an API key. Without keys, the SDK's protection against
// DNS rebinding stays on: a request that arrives on loopback must name a local host. With keys it is
// off, because a web page cannot send the key, and a reverse proxy on the same machine forwards the
// public host name over loopback.
func NewHandler(api http.Handler, keysRequired bool) http.Handler {
	server := NewServer(api)
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: keysRequired},
	)
}

// NewServer builds the MCP server with the engine tools.
func NewServer(api http.Handler) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:  serverName,
		Title: "FUSE workflow engine",
	}, &mcp.ServerOptions{
		// The tools never change while the server runs. By default the SDK offers to announce changes,
		// and clients then keep a request open for them, which proxies cut and clients repeat.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		Instructions: "Operate the FUSE workflow engine. A workflow is a graph schema of nodes " +
			"that call package functions. Use list_packages and get_package to see the functions " +
			"a node can use, validate_schema to check a schema and fix all of its problems, upsert_schema " +
			"to save it, trigger_workflow to run it, and " +
			"get_workflow or get_workflow_trace to follow the run. list_workflows finds past and current runs, " +
			"for example the ones that failed; cancel_workflow stops one, and retry_workflow runs one again " +
			"from the failed step or from the start. replay_workflow and replay_workflows run ended runs again from any step, " +
			"also with a corrected schema. list_schedules shows what runs on a schedule; pause_schedule and " +
			"resume_schedule control it, and backfill_schedule runs a past period. A sleeping workflow may wait for an " +
			"answer: list_awakeables gives the id that resolve_awakeable needs. To check a new prompt or model, " +
			"save the expected answers with save_test_set and save_test_examples, then use run_test_set and " +
			"compare_test_runs.",
	})
	t := &tools{api: api}
	t.register(server)
	t.registerTestSets(server)
	return server
}

// ID inputs. Descriptions come from the jsonschema tags.
type (
	schemaRef struct {
		SchemaID string `json:"schemaId" jsonschema:"the workflow schema id"`
	}
	upsertSchemaInput struct {
		SchemaID string               `json:"schemaId" jsonschema:"the workflow schema id; must match schema.id"`
		Schema   workflow.GraphSchema `json:"schema" jsonschema:"the graph schema: id, name, nodes and edges"`
	}
	validateSchemaInput struct {
		SchemaID string `json:"schemaId" jsonschema:"the id the workflow schema will be saved with"`
		// Not typed as a GraphSchema: the SDK would refuse the first wrong field, and the point is
		// to report every one.
		Schema map[string]any `json:"schema" jsonschema:"the graph schema, as in upsert_schema: id, name, nodes and edges"`
	}
	workflowRef struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow instance id returned by trigger_workflow"`
	}
	workflowResultInput struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow instance id returned by trigger_workflow"`
		Wait       string `json:"wait,omitempty" jsonschema:"how long to wait for the workflow to end, for example 10s; the engine has its own limit"`
	}
	aiSpendInput struct {
		From     string            `json:"from,omitempty" jsonschema:"first day in UTC, for example 2026-12-01; the first of this month when left out"`
		To       string            `json:"to,omitempty" jsonschema:"last day in UTC, included; today when left out"`
		GroupBy  string            `json:"groupBy,omitempty" jsonschema:"schema (default), day, or meta.NAME for a value of the run metadata, for example meta.client"`
		SchemaID string            `json:"schemaId,omitempty" jsonschema:"only runs of this workflow schema"`
		Metadata map[string]string `json:"metadata,omitempty" jsonschema:"only runs with this value of the run metadata; one name at most, and not together with groupBy meta.NAME"`
		Limit    int               `json:"limit,omitempty" jsonschema:"most items to return, up to 1000; 100 when left out"`
	}
	listWorkflowsInput struct {
		SchemaID    string            `json:"schemaId,omitempty" jsonschema:"only runs of this workflow schema; every schema when left out"`
		Status      string            `json:"status,omitempty" jsonschema:"only runs in this state; error means the run failed"`
		From        string            `json:"from,omitempty" jsonschema:"only runs created at or after this RFC 3339 time, for example 2026-01-31T00:00:00Z"`
		To          string            `json:"to,omitempty" jsonschema:"only runs created at or before this RFC 3339 time"`
		Environment string            `json:"environment,omitempty" jsonschema:"only runs of this environment"`
		Error       string            `json:"error,omitempty" jsonschema:"only failed runs whose error has this text"`
		ParentID    string            `json:"parentId,omitempty" jsonschema:"only runs that this workflow instance started, as sub-workflows or by asking another agent"`
		Metadata    map[string]string `json:"metadata,omitempty" jsonschema:"only runs with all of these values, by name; the runMetadata of the schema says which names its runs have"`
		Page        int               `json:"page,omitempty" jsonschema:"the page, from 1; lastPage in the answer tells how many there are"`
		Size        int               `json:"size,omitempty" jsonschema:"runs per page, 20 when left out"`
	}
	cancelWorkflowInput struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow instance id, from trigger_workflow or list_workflows"`
		Reason     string `json:"reason,omitempty" jsonschema:"why the run is cancelled"`
		SkipUndo   bool   `json:"skipUndo,omitempty" jsonschema:"true leaves what the finished steps did as it is, and stops a run that is undoing its steps"`
	}
	retryWorkflowInput struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow instance id, from list_workflows"`
		Strategy   string `json:"strategy,omitempty" jsonschema:"from-failed when left out"`
		ExecID     string `json:"execId,omitempty" jsonschema:"the failed step to run again, from get_workflow_trace; the last one that failed when left out. Only for from-failed"`
	}
	packageRef struct {
		PackageID string `json:"packageId" jsonschema:"the package id, for example fuse/pkg/logic"`
	}
	dataModelRef struct {
		Reference string `json:"reference" jsonschema:"the data model name, for example customer for its latest version or customer@2 for one version"`
	}
	upsertDataModelInput struct {
		ModelID string         `json:"modelId" jsonschema:"the data model name: lower case letters, digits, -, _ and ."`
		Schema  map[string]any `json:"schema" jsonschema:"the JSON Schema of the objects the model describes"`
	}
	dataModelFromSQLInput struct {
		ModelID string `json:"modelId" jsonschema:"the name of the data model to create or update"`
		dtos.DataModelFromSQLRequest
	}
	dataTableRef struct {
		Table string `json:"table" jsonschema:"the data table name, from list_data_tables"`
	}
	upsertDataTableInput struct {
		Name string `json:"name" jsonschema:"the data table name: lower case letters, digits, -, _ and ."`
		dtos.DataTableRequest
	}
	queryDataTableInput struct {
		dataTableRef
		dtos.DataTableQueryRequest
	}
	resolveAwakeableInput struct {
		AwakeableID string         `json:"awakeableId" jsonschema:"the awakeable id the workflow is waiting on, from list_awakeables"`
		Data        map[string]any `json:"data,omitempty" jsonschema:"data passed to the waiting node"`
	}
	resolveByKeyInput struct {
		Key            string         `json:"key" jsonschema:"the key the workflow gave to system/wait"`
		Data           map[string]any `json:"data,omitempty" jsonschema:"data passed to the waiting node"`
		Environment    string         `json:"environment,omitempty" jsonschema:"the environment the workflow runs in, the default of the server when empty"`
		All            bool           `json:"all,omitempty" jsonschema:"answer every workflow that waits for the key"`
		IdempotencyKey string         `json:"idempotencyKey,omitempty" jsonschema:"a repeated call with the same value answers the same workflows and no other"`
	}
)

type tools struct {
	api http.Handler
}

// upsertSchemaInputSchema is the inferred input schema with durations and JSON Schemas written the
// way the API documents them. Inference sees FlexibleDuration as an integer and would refuse "30s",
// and it sees raw JSON as a list of bytes.
func upsertSchemaInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[upsertSchemaInput](&jsonschema.ForOptions{
		TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[workflow.FlexibleDuration](): {
				Types:       []string{"string", "integer"},
				Description: `a duration such as "500ms", "30s" or "5m", or a number of nanoseconds`,
			},
			reflect.TypeFor[json.RawMessage](): {Type: "object", Description: "a JSON Schema"},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("mcpserver: upsert_schema input schema: %v", err)) // fixed Go type: only a programming error gets here
	}
	return schema
}

// maxListedWorkflows keeps a page of list_workflows small enough for an agent's context.
const maxListedWorkflows = 50

// listWorkflowsInputSchema is the inferred input schema with the states and the page limits, so
// that an agent sees them before it calls.
func listWorkflowsInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[listWorkflowsInput](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: list_workflows input schema: %v", err)) // fixed Go type: only a programming error gets here
	}
	schema.Properties["status"].Enum = []any{
		workflow.StateUntriggered.String(), workflow.StateRunning.String(), workflow.StateSleeping.String(),
		workflow.StateFinished.String(), workflow.StateError.String(), workflow.StateCancelled.String(),
	}
	schema.Properties["page"].Minimum = ptr(1.0)
	schema.Properties["size"].Minimum = ptr(1.0)
	schema.Properties["size"].Maximum = ptr(float64(maxListedWorkflows))
	return schema
}

// retryWorkflowInputSchema is the inferred input schema with the strategies the API knows.
func retryWorkflowInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[retryWorkflowInput](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: retry_workflow input schema: %v", err)) // fixed Go type: only a programming error gets here
	}
	schema.Properties["strategy"].Enum = []any{"from-failed", "from-scratch"}
	return schema
}

func (in aiSpendInput) query() string {
	q := url.Values{}
	for key, value := range map[string]string{"from": in.From, "to": in.To, "groupBy": in.GroupBy, "schemaId": in.SchemaID} {
		if value != "" {
			q.Set(key, value)
		}
	}
	for name, value := range in.Metadata {
		q.Set("meta."+name, value)
	}
	if in.Limit != 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	return q.Encode()
}

func (in listWorkflowsInput) query() string {
	q := url.Values{}
	for key, value := range map[string]string{"schemaId": in.SchemaID, "status": in.Status, "from": in.From, "to": in.To,
		"environment": in.Environment, "error": in.Error, "parentId": in.ParentID} {
		if value != "" {
			q.Set(key, value)
		}
	}
	for name, value := range in.Metadata {
		q.Set("meta."+name, value)
	}
	for key, value := range map[string]int{"page": in.Page, "size": in.Size} {
		if value > 0 {
			q.Set(key, strconv.Itoa(value))
		}
	}
	return q.Encode()
}

func (t *tools) register(s *mcp.Server) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: ptr(false)}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_schemas",
		Description: "List the workflow schemas saved in the engine, and whether each one is turned on.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/schemas", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_schema",
		Description: "Get a workflow schema with its nodes and edges.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in schemaRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/schemas/"+url.PathEscape(in.SchemaID), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "validate_schema",
		Description: "Check a workflow schema without saving it. Returns every problem at once with its path in the JSON. " +
			"An error makes upsert_schema fail. A warning can be saved, but the workflow will not run as written, " +
			"for example because an input has the wrong type and its node fails. Use it before upsert_schema.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in validateSchemaInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/schemas/"+url.PathEscape(in.SchemaID)+"/validate", in.Schema)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "upsert_schema",
		Description: "Create or replace a workflow schema. Each save creates a new schema version.",
		InputSchema: upsertSchemaInputSchema(),
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in upsertSchemaInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPut, "/v1/schemas/"+url.PathEscape(in.SchemaID), in.Schema)
	})

	t.registerSchemaSwitch(s)

	mcp.AddTool(s, &mcp.Tool{
		Name: "trigger_workflow",
		Description: "Start a workflow from a schema. Returns the workflow id. Pass idempotencyKey to make retries safe. " +
			"Pass wait, for example 10s, to get the result too: a workflow that takes longer goes on, and " +
			"get_workflow_result reads its result later.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in dtos.TriggerWorkflowRequest) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/workflows/trigger", in)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_workflow_result",
		Description: "Get the output of a workflow that finished, or the error of one that failed. Pass wait to wait for it.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in workflowResultInput) (*mcp.CallToolResult, any, error) {
		path := "/v1/workflows/" + url.PathEscape(in.WorkflowID) + "/result"
		if in.Wait != "" {
			path += "?wait=" + url.QueryEscape(in.Wait)
		}
		return t.call(ctx, req, http.MethodGet, path, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_workflow",
		Description: "Get the status of a workflow instance.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in workflowRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/workflows/"+url.PathEscape(in.WorkflowID), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "get_ai_spend",
		Description: "Get what the AI nodes cost in a period, in US dollars, by workflow schema, day or a value of the run metadata. " +
			"unpricedCalls counts calls whose cost is unknown and is not in costUsd.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in aiSpendInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/ai/spend?"+in.query(), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_workflow_trace",
		Description: "Get the execution trace of a workflow instance: each node run with its input, output and timing.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in workflowRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/workflows/"+url.PathEscape(in.WorkflowID)+"/trace", nil)
	})

	t.registerRuns(s, readOnly)
	t.registerReplays(s, readOnly)
	t.registerSchedules(s, readOnly)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_packages",
		Description: "List the function packages a workflow node can use.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/packages", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_package",
		Description: "Get a package with its functions and their input and output metadata.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in packageRef) (*mcp.CallToolResult, any, error) {
		// Package ids contain slashes, which the route accepts as they are.
		return t.call(ctx, req, http.MethodGet, "/v1/packages/"+in.PackageID, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "delete_package",
		Description: "Delete a package that was registered or imported. It is refused while a workflow uses it, and for " +
			"built-in packages.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in packageRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodDelete, "/v1/packages/"+in.PackageID, nil)
	})

	t.registerDataModels(s, readOnly)
	t.registerDataTables(s, readOnly)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_awakeables",
		Description: "List what a workflow instance is waiting on: the awakeable id, node, deadline, key and filter of each pending wait.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in workflowRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/workflows/"+url.PathEscape(in.WorkflowID)+"/awakeables", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "resolve_awakeable",
		Description: "Resolve an awakeable so the workflow waiting on it continues with the given data.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in resolveAwakeableInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/awakeables/"+url.PathEscape(in.AwakeableID)+"/resolve",
			dtos.ResolveAwakeableRequest{Data: in.Data})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "resolve_by_key",
		Description: "Give data to the workflow that waits for a key, such as an order or a phone number, without its awakeable id. " +
			"Of several, the one that began to wait last, or every one with all.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in resolveByKeyInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/awakeables/resolve", dtos.ResolveByKeyRequest{
			Key: in.Key, Data: in.Data, Environment: in.Environment, All: in.All, IdempotencyKey: in.IdempotencyKey,
		})
	})
}

func (t *tools) registerDataModels(s *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_data_models",
		Description: "List the data models: named JSON Schemas that workflows validate data against and map SQL rows to.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/data-models", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_data_model",
		Description: "Get a data model with its JSON Schema.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in dataModelRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/data-models/"+url.PathEscape(in.Reference), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "upsert_data_model",
		Description: "Create a data model or save its next version. Versions never change, so a workflow can pin one.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in upsertDataModelInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPut, "/v1/data-models/"+url.PathEscape(in.ModelID), in.Schema)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "create_data_model_from_sql",
		Description: "Create a data model from the columns of a table or of a query's result, on Postgres or MySQL. " +
			"Set dryRun to see the schema without saving it.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in dataModelFromSQLInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/data-models/"+url.PathEscape(in.ModelID)+"/from-sql", in.DataModelFromSQLRequest)
	})
}

func (t *tools) registerDataTables(s *mcp.Server, readOnly *mcp.ToolAnnotations) {
	const path = "/v1/data-tables"
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_data_tables",
		Description: "List the tables that query_data_table can read, with the data model of their rows.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, path, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "upsert_data_table",
		Description: "Say that a table of a database may be queried, or replace what was said before. " +
			"It does not make or change the table itself.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in upsertDataTableInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPut, path+"/"+url.PathEscape(in.Name), in.DataTableRequest)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "query_data_table",
		Description: "Read the rows of a data table that fit a filter, page by page. get_data_model shows the fields.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in queryDataTableInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, path+"/"+url.PathEscape(in.Table)+"/query", in.DataTableQueryRequest)
	})
}

// registerRuns adds the tools that find, stop and continue workflow runs.
func (t *tools) registerRuns(s *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "list_workflows",
		Description: "List workflow runs, newest first, with their id, schema, state, metadata, times and the start of " +
			"the error. Filter by schema, state, environment, error, metadata and creation time, and read total before asking for more pages. Use get_workflow_trace to see why one failed.",
		InputSchema: listWorkflowsInputSchema(),
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in listWorkflowsInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/workflows?"+in.query(), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "cancel_workflow",
		Description: "Cancel a running or sleeping workflow and its sub-workflows. It cannot be taken back. " +
			"Finished steps that have an undo are undone first, unless skipUndo is true, and the run stays running until then; " +
			"what the other steps did stays done. The engine stops the run after it answers: check with get_workflow.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in cancelWorkflowInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/workflows/"+url.PathEscape(in.WorkflowID)+"/cancel",
			dtos.CancelWorkflowRequest{Reason: in.Reason, SkipUndo: in.SkipUndo})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "retry_workflow",
		Description: "Run a workflow again. from-failed continues a workflow in the error state from the step that failed, " +
			"under the same id, and its state can still read error for about a second after the answer. from-scratch starts " +
			"a new run with the same input and answers its newWorkflowId. Steps that run again repeat what they did before, " +
			"such as sending a message. from-failed is refused when steps of the run were undone: use replay_workflow.",
		InputSchema: retryWorkflowInputSchema(),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in retryWorkflowInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/workflows/"+url.PathEscape(in.WorkflowID)+"/retry",
			dtos.RetryWorkflowRequest{Strategy: in.Strategy, ExecID: in.ExecID})
	})
}

// call serves one API request in process and turns the response into a tool result. A non-2xx
// status becomes a tool error carrying the API's error body, so the agent can correct itself.
func (t *tools) call(ctx context.Context, req *mcp.CallToolRequest, method, path string, body any) (*mcp.CallToolResult, any, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, path, reader)
	if err != nil {
		return nil, nil, fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if req != nil && req.Extra != nil && req.Extra.Header != nil {
		if authz := req.Extra.Header.Get("Authorization"); authz != "" {
			httpReq.Header.Set("Authorization", authz)
		}
	}

	rec := httptest.NewRecorder()
	t.api.ServeHTTP(rec, httpReq)

	text := rec.Body.String()
	if text == "" {
		text = http.StatusText(rec.Code)
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	if rec.Code < 200 || rec.Code > 299 {
		result.IsError = true
		result.Content = []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("HTTP %d: %s", rec.Code, text)}}
	}
	return result, nil, nil
}

func ptr[T any](v T) *T { return &v }

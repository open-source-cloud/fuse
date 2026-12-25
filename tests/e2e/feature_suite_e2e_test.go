//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests run one real workflow per feature and check what the nodes returned, so they can
// also be pointed at a deployed engine. What needs more than the engine is turned on by variable:
//
//	E2E_API_KEY        key sent as a bearer token when API keys are enforced
//	E2E_NETWORK=1      the engine may reach the internet
//	E2E_A2A_SELF_URL   address where the engine reaches itself, allowed in A2A_ALLOWED_PRIVATE_NETWORKS
//	E2E_TESSERACT=1    the engine's image has tesseract
//	E2E_AI_PROVIDER    a configured LLM provider, with E2E_AI_MODEL
//	E2E_DECISION_MODEL a decision model on OpenRouter

const (
	fnNil    = "fuse/pkg/debug/nil"
	fnSum    = "fuse/pkg/logic/sum"
	finished = "finished"
	timeout  = 90 * time.Second
)

type inputs map[string]any

// from reads a value from an earlier node.
type from string

func requireEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set", name)
	}
	return v
}

func featureClient(t *testing.T) *fuse.Client {
	t.Helper()
	hc, base := RequireE2E(t)
	c, err := fuse.NewClient(base, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	return c
}

func edge(fromID, toID string, in inputs) fuse.Edge {
	e := fuse.Edge{ID: fromID + "-" + toID, From: fromID, To: toID}
	for name, v := range in {
		m := fuse.InputMapping{Source: fuse.SourceSchema, Value: v, MapTo: name}
		if ref, ok := v.(from); ok {
			m = fuse.InputMapping{Source: fuse.SourceFlow, Variable: string(ref), MapTo: name}
		}
		e.Input = append(e.Input, m)
	}
	return e
}

type step struct {
	id, function string
	in           inputs
}

// chain builds a schema that runs the steps one after the other.
func chain(id string, steps ...step) fuse.Schema {
	s := fuse.Schema{ID: "e2e-feature-" + id, Name: "e2e feature " + id, Nodes: []fuse.Node{{ID: "start", Function: fnNil}}}
	previous := "start"
	for _, st := range steps {
		s.Nodes = append(s.Nodes, fuse.Node{ID: st.id, Function: st.function})
		s.Edges = append(s.Edges, edge(previous, st.id, st.in))
		previous = st.id
	}
	return s
}

// run saves and triggers the schema and returns the trace once the workflow finished.
func run(t *testing.T, schema fuse.Schema) *fuse.ExecutionTrace {
	t.Helper()
	c := featureClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	started, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)
	hc, base := RequireE2E(t)
	final, err := WaitForWorkflowTerminal(hc, base, started.WorkflowID, timeout)
	require.NoError(t, err)
	trace, err := c.GetWorkflowTrace(ctx, started.WorkflowID)
	require.NoError(t, err)
	if final.Status != finished {
		for _, s := range trace.Steps {
			if s.Error != nil {
				t.Logf("node %s: %s", s.FunctionNodeID, *s.Error)
			}
		}
	}
	require.Equal(t, finished, final.Status, "workflow %s", started.WorkflowID)
	return trace
}

// outputs returns what a node returned, one entry per execution.
func outputs(trace *fuse.ExecutionTrace, node string) []map[string]any {
	var all []map[string]any
	for _, s := range trace.Steps {
		if s.FunctionNodeID == node && s.Output != nil {
			all = append(all, s.Output.Data)
		}
	}
	return all
}

func output(t *testing.T, trace *fuse.ExecutionTrace, node string) map[string]any {
	t.Helper()
	all := outputs(trace, node)
	require.Len(t, all, 1, "executions of node %s", node)
	return all[0]
}

func TestE2E_feature_dataPackage_reportsSalesFromACSV(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "data-sales-report-example")
	id, final := TriggerAndWaitTerminal(t, client, base, "data-sales-report-example", timeout)
	require.Equal(t, finished, final.Status)

	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), id)
	require.NoError(t, err)

	assert.Equal(t, []any{
		map[string]any{"customer": "Ana", "orders": 1.0, "total": 2469.12},
		map[string]any{"customer": "Bia", "orders": 2.0, "total": 30.3},
	}, output(t, trace, "sort")["items"])
}

func TestE2E_feature_dataFrame_passesRowsAsFiles(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "data-frame-example")
	id, final := TriggerAndWaitTerminal(t, client, base, "data-frame-example", timeout)
	require.Equal(t, finished, final.Status)

	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), id)
	require.NoError(t, err)

	assert.NotContains(t, output(t, trace, "window"), "items", "only the reference travels")
	fit := output(t, trace, "fit")
	assert.InDelta(t, 20, fit["count"], 0)
	assert.InDelta(t, 0.99, fit["r2"], 0.01)
	items, ok := output(t, trace, "predict")["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 20)
	assert.Contains(t, items[19], "predicted_total")
	assert.Contains(t, items[19], "average")
}

func TestE2E_feature_analysis_answersThreeQuestions(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "analysis-example")
	id, final := TriggerAndWaitTerminal(t, client, base, "analysis-example", timeout)
	require.Equal(t, finished, final.Status)

	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), id)
	require.NoError(t, err)

	pairs := output(t, trace, "reconcile")
	assert.InDelta(t, 4, pairs["matched"], 0)
	assert.InDelta(t, 1, pairs["leftOnly"], 0)
	assert.InDelta(t, 1, pairs["rightOnly"], 0)
	assert.InDelta(t, 1, output(t, trace, "anomalies")["count"], 0)
	next := output(t, trace, "forecast")
	assert.Equal(t, true, next["enough"])
	assert.InDelta(t, 3, next["count"], 0)
}

func TestE2E_feature_analysis_helpsToDecide(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "decisions-example")
	id, final := TriggerAndWaitTerminal(t, client, base, "decisions-example", timeout)
	require.Equal(t, finished, final.Status)

	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), id)
	require.NoError(t, err)

	first, ok := output(t, trace, "curve")["items"].([]any)
	require.True(t, ok)
	require.Len(t, first, 3)
	assert.Subset(t, first[0], map[string]any{"product": "vase", "class": "A"})
	assert.InDelta(t, 4, output(t, trace, "customers")["count"], 0)
	assert.InDelta(t, 3, output(t, trace, "what-if")["count"], 0)
	assert.InDelta(t, 510, output(t, trace, "pick-jobs")["total"], 0)
	assert.InDelta(t, 0, output(t, trace, "queue")["lateJobs"], 0)
	assert.Equal(t, "new", output(t, trace, "page-test")["winner"])
}

func TestE2E_feature_fiscalNote_readsAmountsFromTheXML(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "fiscal-note-example")
	id, final := TriggerAndWaitTerminal(t, client, base, "fiscal-note-example", timeout)
	require.Equal(t, finished, final.Status)

	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), id)
	require.NoError(t, err)

	out := output(t, trace, "read")
	assert.InDelta(t, 1, out["count"], 0)
	assert.Contains(t, toJSON(t, out["notes"]), `"112.30"`)
}

func TestE2E_feature_documentToPDF_isReadBack(t *testing.T) {
	t.Parallel()
	const key = "e2e/feature/invoice.pdf"

	trace := run(t, chain("pdf",
		step{"pdf", "fuse/pkg/document/to-pdf", inputs{
			"markdown": "# Invoice {{.number}}\n\nCustomer: {{.client}}\n\n| Item | Total |\n| --- | --- |\n{{range .items}}| {{.name}} | {{.total}} |\n{{end}}",
			"data": map[string]any{"number": "2027-001", "client": "Example Ltd",
				"items": []any{map[string]any{"name": "Support", "total": "1500.00"}}},
			"output": key,
		}},
		step{"info", "fuse/pkg/pdf/info", inputs{"file": from("pdf.file")}},
		step{"text", "fuse/pkg/pdf/to-text", inputs{"file": from("pdf.file")}},
		step{"markdown", "fuse/pkg/pdf/to-markdown", inputs{"file": from("pdf.file")}},
		step{"images", "fuse/pkg/pdf/to-images", inputs{"file": from("pdf.file"), "dpi": 72, "prefix": "e2e/feature/invoice-page"}},
		step{"merged", "fuse/pkg/pdf/merge", inputs{"files": []string{key, key}, "output": "e2e/feature/merged.pdf"}},
		step{"page", "fuse/pkg/pdf/extract-pages", inputs{"file": from("merged.file"), "pages": "2", "output": "e2e/feature/page.pdf"}},
	))

	assert.InDelta(t, 1, output(t, trace, "info")["pageCount"], 0)
	assert.Contains(t, output(t, trace, "text")["text"], "Example Ltd")
	assert.Contains(t, output(t, trace, "markdown")["markdown"], "# Invoice 2027-001")
	assert.InDelta(t, 1, output(t, trace, "images")["count"], 0)
	assert.InDelta(t, 2, output(t, trace, "merged")["pageCount"], 0)
	assert.InDelta(t, 1, output(t, trace, "page")["pageCount"], 0)
}

func TestE2E_feature_officeFiles_areWrittenAndReadBack(t *testing.T) {
	t.Parallel()
	const markdown = "# Report\n\n- first\n- second\n"

	trace := run(t, chain("office",
		step{"docx", "fuse/pkg/document/to-docx", inputs{"markdown": markdown, "output": "e2e/feature/report.docx"}},
		step{"pptx", "fuse/pkg/document/to-pptx", inputs{"markdown": markdown, "output": "e2e/feature/report.pptx"}},
		step{"xlsx", "fuse/pkg/sheet/xlsx-write", inputs{
			"rows":    []any{map[string]any{"id": "007", "total": "1234.5"}},
			"columns": []string{"id", "total"}, "formats": map[string]any{"total": "#,##0.00"}, "style": true,
			"file": "e2e/feature/report.xlsx",
		}},
		step{"read", "fuse/pkg/sheet/xlsx-read", inputs{"file": from("xlsx.file")}},
		step{"csv", "fuse/pkg/sheet/csv-write", inputs{"rows": from("read.rows"), "columns": []string{"id"}}},
	))

	assert.Positive(t, output(t, trace, "docx")["size"])
	assert.InDelta(t, 1, output(t, trace, "pptx")["slides"], 0)
	assert.Contains(t, output(t, trace, "csv")["content"], "007", "leading zeros are kept")
}

func TestE2E_feature_zip_isWrittenAndReadBack(t *testing.T) {
	t.Parallel()

	trace := run(t, chain("zip",
		step{"csv", "fuse/pkg/sheet/csv-write", inputs{
			"rows": []any{map[string]any{"id": "007"}}, "columns": []string{"id"}, "file": "e2e/feature/zip/orders.csv",
		}},
		step{"zip", "fuse/pkg/archive/zip-write", inputs{
			"entries": []any{"e2e/feature/zip/orders.csv", map[string]any{"name": "notes/readme.txt", "text": "ação"}},
			"output":  "e2e/feature/zip/all.zip",
		}},
		step{"read", "fuse/pkg/archive/zip-read", inputs{"file": from("zip.file")}},
		step{"again", "fuse/pkg/archive/zip-write", inputs{"entries": from("read.entries")}},
	))

	entries := output(t, trace, "read")["entries"].([]any)
	require.Len(t, entries, 2)
	assert.Equal(t, "orders.csv", entries[0].(map[string]any)["name"])
	assert.Contains(t, entries[0].(map[string]any)["text"], "007")
	assert.Equal(t, "ação", entries[1].(map[string]any)["text"])
	assert.InDelta(t, 2, output(t, trace, "again")["count"], 0)
}

func TestE2E_feature_foreach_runsABodyWithTwoNodes(t *testing.T) {
	t.Parallel()
	schema := fuse.Schema{
		ID: "e2e-feature-foreach", Name: "e2e feature foreach",
		Nodes: []fuse.Node{
			{ID: "start", Function: fnNil}, {ID: "loop", Function: "system/foreach"},
			{ID: "double", Function: fnSum}, {ID: "plus", Function: fnSum}, {ID: "done", Function: fnNil},
		},
		Edges: []fuse.Edge{
			edge("start", "loop", inputs{"items": []any{[]any{1, 1}, []any{2, 2}, []any{3, 3}}, "concurrency": 2}),
			edge("loop", "double", inputs{"values": from("loop.item")}),
			edge("double", "plus", inputs{"values": from("double.sum")}),
			edge("loop", "done", nil),
		},
	}
	schema.Edges[1].Conditional = &fuse.EdgeCondition{Name: "each", Value: "each"}
	schema.Edges[3].Conditional = &fuse.EdgeCondition{Name: "done", Value: "done"}

	trace := run(t, schema)

	results := outputs(trace, "plus")
	sums := make([]any, 0, len(results))
	for _, out := range results {
		sums = append(sums, out["sum"])
	}
	assert.ElementsMatch(t, []any{2.0, 4.0, 6.0}, sums)
	assert.Len(t, outputs(trace, "done"), 1)
}

func TestE2E_feature_foreach_bodyStartsWithASystemNode(t *testing.T) {
	t.Parallel()
	run(t, chain("foreach-child", step{"sum", fnSum, inputs{"values": []any{1, 1}}}))
	for name, first := range map[string]step{
		"subworkflow":       {"first", "system/subworkflow", inputs{"schemaId": "e2e-feature-foreach-child"}},
		"async-subworkflow": {"first", "system/subworkflow", inputs{"schemaId": "e2e-feature-foreach-child", "async": true}},
		"sleep":             {"first", "system/sleep", inputs{"duration": "200ms"}},
		"foreach":           {"first", "system/foreach", inputs{"items": []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			schema := fuse.Schema{
				ID: "e2e-feature-foreach-first-" + name, Name: "e2e feature foreach first " + name,
				Nodes: []fuse.Node{
					{ID: "start", Function: fnNil}, {ID: "loop", Function: "system/foreach"},
					{ID: first.id, Function: first.function}, {ID: "done", Function: fnNil},
				},
				Edges: []fuse.Edge{
					edge("start", "loop", inputs{"items": []any{"a", "b", "c"}, "concurrency": 2}),
					edge("loop", first.id, first.in), edge("loop", "done", nil),
				},
			}
			schema.Edges[1].Conditional = &fuse.EdgeCondition{Name: "each", Value: "each"}
			schema.Edges[2].Conditional = &fuse.EdgeCondition{Name: "done", Value: "done"}

			trace := run(t, schema)

			results := outputs(trace, first.id)
			assert.Len(t, results, 3)
			for _, out := range results {
				assert.NotEmpty(t, out, "a step that is skipped has no output")
			}
			assert.Len(t, outputs(trace, "done"), 1)
		})
	}
}

func TestE2E_feature_edges_followOnlyWhatApplies(t *testing.T) {
	t.Parallel()
	schema := chain("edges",
		step{"sum", fnSum, inputs{"values": []any{1, 2}}},
		step{"next", fnNil, nil},
	)
	schema.Nodes = append(schema.Nodes, fuse.Node{ID: "failed", Function: fnNil})
	onError := edge("sum", "failed", nil)
	onError.OnError = true
	schema.Edges = append(schema.Edges, onError)

	trace := run(t, schema)

	assert.Len(t, outputs(trace, "next"), 1)
	assert.Empty(t, outputs(trace, "failed"), "the onError edge is only for failures")
}

func TestE2E_feature_subWorkflowThatFails_failsItsStep(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	child := chain("failing-child", step{"total", fnSum, inputs{"values": []int{1, 2}}})
	child.Output = &fuse.OutputContract{Value: "total.sum", DataContract: fuse.DataContract{Schema: json.RawMessage(`{"type":"string"}`)}}
	_, err := c.UpsertSchema(t.Context(), child.ID, child)
	require.NoError(t, err)

	t.Run("without an error edge the workflow fails", func(t *testing.T) {
		parent := chain("failing-child-parent", step{"child", "system/subworkflow", inputs{"schemaId": child.ID}}, step{"next", fnNil, nil})
		_, err := c.UpsertSchema(t.Context(), parent.ID, parent)
		require.NoError(t, err)

		got, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: parent.ID, Wait: "20s"})

		require.NoError(t, err)
		assert.Equal(t, "error", got.Status)
		assert.Contains(t, got.Error, "ended in state error")
	})

	t.Run("the error edge reads how it ended", func(t *testing.T) {
		parent := chain("failing-child-rescue", step{"child", "system/subworkflow", inputs{"schemaId": child.ID}}, step{"next", fnNil, nil})
		parent.Nodes = append(parent.Nodes, fuse.Node{ID: "rescue", Function: "fuse/pkg/logic/if"})
		onError := edge("child", "rescue", inputs{"expression": `status == "error" && error contains "ended in state"`, "status": from("child.status"), "error": from("child.error")})
		onError.OnError = true
		parent.Edges = append(parent.Edges, onError)

		trace := run(t, parent)

		assert.Empty(t, outputs(trace, "next"))
		assert.Equal(t, true, output(t, trace, "rescue")["result"])
	})
}

// The condition node returns true. Whatever branches match have to run and meet again at the join.
func TestE2E_feature_branches_runAndJoin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		id          string
		left, right *fuse.EdgeCondition
		wantRight   int
	}{
		{"without-condition", nil, &fuse.EdgeCondition{Name: "yes", Value: true}, 1},
		{"two-names", &fuse.EdgeCondition{Name: "yes", Value: true}, &fuse.EdgeCondition{Name: "also", Value: true}, 1},
		{"either-or", &fuse.EdgeCondition{Name: "result", Value: true}, &fuse.EdgeCondition{Name: "result", Value: false}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			schema := chain("branches-"+tt.id, step{"check", "fuse/pkg/logic/if", inputs{"expression": "1 < 2"}})
			schema.Nodes = append(schema.Nodes, fuse.Node{ID: "left", Function: fnNil},
				fuse.Node{ID: "right", Function: fnNil}, fuse.Node{ID: "join", Function: fnNil})
			left, right := edge("check", "left", nil), edge("check", "right", nil)
			left.Conditional, right.Conditional = tt.left, tt.right
			schema.Edges = append(schema.Edges, left, right, edge("left", "join", nil), edge("right", "join", nil))

			trace := run(t, schema)

			assert.Len(t, outputs(trace, "left"), 1)
			assert.Len(t, outputs(trace, "right"), tt.wantRight)
			assert.Len(t, outputs(trace, "join"), 1)
		})
	}
}

func TestE2E_feature_dataModel_shapesRows(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	schema := `{"type":"object","required":["id"],"properties":{"id":{"type":"integer"},"active":{"type":"boolean"},` +
		`"address":{"type":["object","null"],"properties":{"city":{"type":"string"}}}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/v1/data-models/e2e-customer", strings.NewReader(schema))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	res, err := hc.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)

	trace := run(t, chain("data-model",
		step{"check", "fuse/pkg/data/validate", inputs{
			"dataModel": "e2e-customer", "shape": true, "onError": "skip",
			"items": []any{
				map[string]any{"id": "7", "active": 1, "address.city": "Curitiba"},
				map[string]any{"id": "seven"},
			},
		}},
	))

	out := output(t, trace, "check")
	assert.Equal(t, []any{map[string]any{"id": 7.0, "active": true, "address": map[string]any{"city": "Curitiba"}}}, out["items"])
	assert.EqualValues(t, 1, out["errorCount"])
}

func TestE2E_feature_mcp_savesAndRunsAWorkflow(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "fuse-e2e", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: hc}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	names := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	assert.Contains(t, names, "upsert_schema")
	assert.Contains(t, names, "list_awakeables")

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "upsert_schema", Arguments: map[string]any{
		"schemaId": "e2e-feature-mcp",
		"schema": map[string]any{
			"id": "e2e-feature-mcp", "name": "e2e feature mcp",
			"nodes": []any{
				map[string]any{"id": "start", "function": fnNil},
				map[string]any{"id": "next", "function": fnNil, "timeout": map[string]any{"execution": "5m"}},
			},
			"edges": []any{map[string]any{"id": "e", "from": "start", "to": "next"}},
		},
	}})
	require.NoError(t, err)
	require.False(t, res.IsError, toJSON(t, res.Content))
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "trigger_workflow", Arguments: map[string]any{"schemaID": "e2e-feature-mcp"}})
	require.NoError(t, err)
	assert.False(t, res.IsError, toJSON(t, res.Content))
}

// The engine calls, as an outside agent, a workflow that it publishes itself. The agent asks a
// question, and its answer is what the caller sends next.
func TestE2E_feature_a2a_callsAPublishedWorkflowThatAsksAQuestion(t *testing.T) {
	t.Parallel()
	self := requireEnv(t, "E2E_A2A_SELF_URL")

	agent := chain("a2a-agent", step{"ask", "system/wait", nil})
	agent.A2A = &fuse.A2AConfig{
		Enabled: true, Description: "Repeats your answer", Output: "ask.data.message",
		Questions: []fuse.A2AQuestion{{Node: "ask", Prompt: "Which year?"}},
	}
	_, err := featureClient(t).UpsertSchema(context.Background(), agent.ID, agent)
	require.NoError(t, err)

	connection := func(more inputs) inputs {
		in := inputs{"url": self + "/a2a/" + agent.ID + "/.well-known/agent-card.json", "timeout": 60}
		if key := os.Getenv("E2E_API_KEY"); key != "" {
			in["token"] = key
		}
		for name, value := range more {
			in[name] = value
		}
		return in
	}
	trace := run(t, chain("a2a-caller",
		step{"question", "fuse/pkg/a2a/send", connection(inputs{"message": "How much?"})},
		step{"answer", "fuse/pkg/a2a/send", connection(inputs{
			"message": "2026", "taskId": from("question.taskId"), "contextId": from("question.contextId"),
		})},
	))

	question, answer := output(t, trace, "question"), output(t, trace, "answer")
	assert.Equal(t, "input-required", question["state"])
	assert.Equal(t, "Which year?", question["text"])
	assert.Equal(t, "completed", answer["state"])
	assert.Equal(t, "2026", answer["text"])
	assert.Equal(t, question["taskId"], answer["taskId"])
	assert.Equal(t, question["contextId"], answer["contextId"])
}

func TestE2E_feature_network_downloadsAFileAndCallsBrasilAPI(t *testing.T) {
	t.Parallel()
	requireEnv(t, "E2E_NETWORK")

	trace := run(t, chain("network",
		// A plain text file: some object stores refuse HTML, and the README starts with it.
		step{"file", "fuse/pkg/http/download", inputs{
			"url":  "https://raw.githubusercontent.com/open-source-cloud/fuse/main/LICENSE",
			"file": "e2e/feature/license.txt",
		}},
		step{"cep", "fuse/pkg/brasilapi/cep-v1", inputs{"cep": "01001000"}},
	))

	assert.Positive(t, output(t, trace, "file")["size"])
	assert.Contains(t, toJSON(t, output(t, trace, "cep")), "SP")
}

func TestE2E_feature_ocr_readsAScannedPage(t *testing.T) {
	t.Parallel()
	requireEnv(t, "E2E_TESSERACT")

	trace := run(t, chain("ocr",
		step{"pdf", "fuse/pkg/document/to-pdf", inputs{"markdown": "# Scanned page\n\nHello from the test", "output": "e2e/feature/scan.pdf"}},
		step{"ocr", "fuse/pkg/ocr/tesseract", inputs{"file": from("pdf.file")}},
	))

	assert.Contains(t, output(t, trace, "ocr")["text"], "Hello from the test")
}

func aiInputs(t *testing.T, in inputs) inputs {
	t.Helper()
	in["provider"] = requireEnv(t, "E2E_AI_PROVIDER")
	if model := os.Getenv("E2E_AI_MODEL"); model != "" {
		in["model"] = model
	}
	return in
}

func TestE2E_feature_ai_answersInEveryNode(t *testing.T) {
	t.Parallel()
	const text = "Order 4417 from Ana arrived broken. She wants 129.90 back."

	trace := run(t, chain("ai",
		step{"chat", "fuse/pkg/ai/chat", aiInputs(t, inputs{"input": "Reply with the single word: ready"})},
		step{"extract", "fuse/pkg/ai/extract", aiInputs(t, inputs{"input": text, "schema": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"order", "customer"},
			"properties": map[string]any{
				"order":    map[string]any{"type": "string"},
				"customer": map[string]any{"type": "object", "additionalProperties": false, "required": []any{"name"}, "properties": map[string]any{"name": map[string]any{"type": "string"}}},
			},
		}})},
		step{"classify", "fuse/pkg/ai/classify", aiInputs(t, inputs{"input": text, "classes": []any{"refund", "praise"}})},
		step{"agent", "fuse/pkg/ai/agent", aiInputs(t, inputs{
			"input": "Use the sum tool to add 1234 and 4321, then reply with the result only.", "allowedTools": []any{fnSum},
		})},
	))

	assert.Contains(t, strings.ToLower(toJSON(t, output(t, trace, "chat")["output"])), "ready")
	extracted := toJSON(t, output(t, trace, "extract")["output"])
	assert.Contains(t, extracted, "4417")
	assert.Contains(t, extracted, "Ana")
	assert.Contains(t, toJSON(t, output(t, trace, "classify")["output"]), "refund")
	assert.Contains(t, strings.ReplaceAll(toJSON(t, output(t, trace, "agent")["output"]), ",", ""), "5555")
	assert.Contains(t, toJSON(t, output(t, trace, "agent")["steps"]), "sum", "the agent called the tool")
}

// The first call spends more than the limit of the run, so the second one is refused before it is made.
func TestE2E_feature_ai_spendLimitStopsTheNextCall(t *testing.T) {
	t.Parallel()
	limit := 0.0000001
	schema := chain("ai-spend-limit",
		step{"first", "fuse/pkg/ai/chat", aiInputs(t, inputs{"input": "Reply with the single word: ready"})},
		step{"second", "fuse/pkg/ai/chat", aiInputs(t, inputs{"input": "Reply with the single word: ready"})},
	)
	schema.SpendLimit = &fuse.SpendLimit{RunUSD: &limit}

	trace := waitTrace(t, startSchema(t, schema), failed)

	assert.NotEmpty(t, output(t, trace, "first")["output"])
	last := trace.Steps[len(trace.Steps)-1]
	assert.Equal(t, "second", last.FunctionNodeID)
	assert.Contains(t, toJSON(t, last), "AI spending limit reached")
}

func TestE2E_feature_ai_decides(t *testing.T) {
	t.Parallel()
	model := requireEnv(t, "E2E_DECISION_MODEL")

	trace := run(t, chain("ai-decide", step{"decide", "fuse/pkg/ai/decide", inputs{
		"input": "The box was crushed. I want my money back.", "models": []any{model},
		"questions": []any{map[string]any{"name": "refund", "question": "Is the customer asking for a refund?"}},
	}}))

	assert.Contains(t, toJSON(t, output(t, trace, "decide")["output"]), `"answer":true`)
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

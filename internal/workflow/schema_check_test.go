package workflow_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func schemaLookups() workflow.SchemaLookups {
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil).List() {
		registry.Register(pkg)
	}
	return workflow.SchemaLookups{
		Function:     services.FunctionLookup(registry),
		SchemaExists: func(id string) (bool, error) { return id == "saved", nil },
	}
}

// problemsOf checks a schema and returns "severity code path" for each problem.
func problemsOf(t *testing.T, schema string) []string {
	t.Helper()
	require.True(t, json.Valid([]byte(schema)), "the test schema must be valid JSON: %s", schema)
	problems, err := workflow.CheckSchema("s", []byte(schema), schemaLookups())
	require.NoError(t, err)
	got := make([]string, len(problems))
	for i, p := range problems {
		assert.NotEmpty(t, p.Message)
		got[i] = strings.Join([]string{string(p.Severity), p.Code, p.Path}, " ")
	}
	return got
}

// schemaOf builds a schema from its nodes and edges, with more top-level fields in extra.
func schemaOf(nodes, edges, extra string) string {
	return `{"id":"s","name":"s","nodes":[` + nodes + `],"edges":[` + edges + `]` + extra + `}`
}

const (
	nilNode   = `{"id":"start","function":"fuse/pkg/debug/nil"}`
	sumNode   = `{"id":"sum","function":"fuse/pkg/logic/sum"}`
	randNode  = `{"id":"rand","function":"fuse/pkg/logic/rand"}`
	ifNode    = `{"id":"if","function":"fuse/pkg/logic/if"}`
	endNode   = `{"id":"end","function":"fuse/pkg/debug/nil"}`
	loopNode  = `{"id":"loop","function":"system/foreach"}`
	startToIf = `{"id":"e1","from":"start","to":"if","input":[{"source":"schema","value":"true","mapTo":"expression"}]}`
	toLoop    = `{"id":"e1","from":"start","to":"loop","input":[{"source":"flow","variable":"start.rows","mapTo":"items"}]}`
)

func toSum(input string) string {
	return schemaOf(nilNode+","+sumNode, `{"id":"e1","from":"start","to":"sum","input":[`+input+`]}`, "")
}

// withUndo gives the middle of three steps an undo.
func withUndo(undo string) string {
	return schemaOf(nilNode+`,{"id":"sum","function":"fuse/pkg/logic/sum","undo":`+undo+`},`+endNode,
		`{"id":"e1","from":"start","to":"sum","input":[{"source":"schema","value":[1],"mapTo":"values"}]},{"id":"e2","from":"sum","to":"end"}`, "")
}

func fromIf(conditional string) string {
	return schemaOf(nilNode+","+ifNode+","+endNode, startToIf+`,{"id":"e2","from":"if","to":"end","conditional":`+conditional+`}`, "")
}

func withTrigger(config string) string {
	return schemaOf(nilNode+","+endNode, `{"id":"e1","from":"start","to":"end"}`, `,"triggerConfig":`+config)
}

func TestCheckSchema_Problems(t *testing.T) {
	const input = "edges[0].input[0]"
	tests := []struct {
		name   string
		schema string
		want   []string
	}{
		{name: "nothing wrong", schema: toSum(`{"source":"schema","value":[1,2],"mapTo":"values"}`)},
		// What a save refuses
		{name: "not an object", schema: `null`, want: []string{"error wrong_type "}},
		{name: "empty lists", schema: schemaOf("", "", ""), want: []string{"error invalid_value nodes", "error invalid_value edges"}},
		{name: "missing fields", schema: `{}`, want: []string{"error invalid_value name", "error invalid_value nodes", "error invalid_value edges"}},
		{
			name:   "null node",
			schema: schemaOf(nilNode+",null,"+endNode, `{"id":"e1","from":"start","to":"end"}`, ""),
			want:   []string{"error wrong_type nodes[1]"},
		},
		{
			name: "every wrong type at once",
			schema: `{"id":"s","name":7,"nodes":[{"id":"a","function":"fuse/pkg/debug/nil","retry":{"maxAttempts":1.5,` +
				`"backoff":{"type":"fixed","initialInterval":"soon","maxInterval":"1s"}}}],` +
				`"edges":[{"id":"e","from":"a","to":"a","onError":"yes"}]}`,
			want: []string{
				"error wrong_type edges[0].onError", "error wrong_type name", "error wrong_type nodes[0].retry.backoff.initialInterval",
				"error wrong_type nodes[0].retry.maxAttempts",
			},
		},
		{
			name: "rules of the fields",
			schema: schemaOf(`{"id":"a","function":"fuse/pkg/debug/nil","merge":{"strategy":"zip"}}`,
				`{"id":"e","from":"a","to":"a"}`, `,"concurrency":{"limit":0}`),
			want: []string{"error invalid_value nodes[0].merge.strategy", "error invalid_value concurrency.limit"},
		},
		{
			name: "edges and functions that do not exist",
			schema: schemaOf(nilNode+`,{"id":"a","function":"wait"},{"id":"b","function":"no/such"},{"id":"c","function":"system/nope"}`,
				`{"id":"e1","from":"start","to":"x"},{"id":"e2","from":"y","to":"a"},{"id":"e3","from":"start","to":"a"},`+
					`{"id":"e4","from":"a","to":"b"},{"id":"e5","from":"b","to":"c"}`, ""),
			want: []string{
				"error unknown_node edges[0].to", "error unknown_node edges[1].from", "error unknown_function nodes[1].function",
				"error unknown_function nodes[2].function", "error unknown_function nodes[3].function",
			},
		},
		{
			name: "sql text from data",
			schema: schemaOf(nilNode+`,{"id":"q","function":"fuse/pkg/sql/query"}`,
				`{"id":"e1","from":"start","to":"q","input":[{"source":"secret","variable":"DSN","mapTo":"dsn"},`+
					`{"source":"flow","variable":"start.sql","mapTo":"sql"}]}`, ""),
			want: []string{"error input_not_allowed edges[0].input[1]"},
		},
		// What a save accepts and a run gets wrong
		{
			name:   "unknown field",
			schema: schemaOf(nilNode+","+endNode, `{"id":"e1","from":"start","to":"end","condition":{"name":"x"}}`, ""),
			want:   []string{"warning unknown_field edges[0].condition"},
		},
		{
			name:   "ids used twice",
			schema: schemaOf(nilNode+","+endNode+","+endNode, `{"id":"e1","from":"start","to":"end"},{"id":"e1","from":"start","to":"end"}`, ""),
			want:   []string{"warning duplicate_id nodes[2].id", "warning duplicate_id edges[1].id"},
		},
		{
			name:   "unreachable node",
			schema: schemaOf(nilNode+","+endNode+`,{"id":"alone","function":"fuse/pkg/debug/nil"}`, `{"id":"e1","from":"start","to":"end"}`, ""),
			want:   []string{"warning unreachable_node nodes[2]"},
		},
		{name: "text where numbers go", schema: toSum(`{"source":"schema","value":"abc","mapTo":"values"}`), want: []string{"warning input_type_mismatch " + input + ".value"}},
		{name: "unknown input", schema: toSum(`{"source":"schema","value":[1],"mapTo":"numbers"}`), want: []string{"warning unknown_input " + input + ".mapTo", "warning missing_input nodes[1]"}},
		{name: "no mapTo", schema: toSum(`{"source":"schema","value":[1]}`), want: []string{"warning invalid_mapping " + input + ".mapTo", "warning missing_input nodes[1]"}},
		{name: "unknown source", schema: toSum(`{"source":"node","variable":"start.x","mapTo":"values"}`), want: []string{"warning invalid_mapping " + input + ".source"}},
		{name: "secret without a name", schema: toSum(`{"source":"secret","mapTo":"values"}`), want: []string{"warning invalid_mapping " + input + ".variable"}},
		{name: "credential without a field", schema: toSum(`{"source":"credential","variable":"db","mapTo":"values"}`), want: []string{"warning invalid_mapping " + input + ".variable"}},
		{name: "payload of the trigger", schema: toSum(`{"source":"flow","variable":"start.numbers","mapTo":"values"}`)},
		{name: "whole payload as a number", schema: toSum(`{"source":"flow","variable":"start","mapTo":"values"}`), want: []string{"warning input_type_mismatch " + input + ".variable"}},
		{
			name: "whole output",
			schema: schemaOf(nilNode+`,{"id":"make","function":"fuse/pkg/data/transform"},`+randNode+`,{"id":"again","function":"system/subworkflow"}`,
				`{"id":"e1","from":"start","to":"make","input":[{"source":"flow","variable":"start","mapTo":"values"},{"source":"schema","value":[],"mapTo":"data"},{"source":"schema","value":{"a":"1"},"mapTo":"fields"}]},`+
					`{"id":"e2","from":"make","to":"rand"},`+
					`{"id":"e3","from":"rand","to":"again","input":[{"source":"schema","value":"saved","mapTo":"schemaId"},{"source":"flow","variable":"rand","mapTo":"input"}]}`, ""),
			want: []string{"warning unknown_output edges[2].input[1].variable"},
		},
		{name: "flow from no node", schema: toSum(`{"source":"flow","variable":"numbers","mapTo":"values"}`), want: []string{"warning invalid_mapping " + input + ".variable"}},
		{
			name: "flow from a node that runs later",
			schema: schemaOf(nilNode+","+sumNode+","+randNode, `{"id":"e1","from":"start","to":"sum","input":[{"source":"flow","variable":"rand.rand","mapTo":"values"}]},`+
				`{"id":"e2","from":"sum","to":"rand"}`, ""),
			want: []string{"warning output_not_ready " + input + ".variable"},
		},
		{
			name: "flow from an output that does not exist",
			schema: schemaOf(nilNode+","+randNode+","+sumNode, `{"id":"e1","from":"start","to":"rand"},`+
				`{"id":"e2","from":"rand","to":"sum","input":[{"source":"flow","variable":"rand.value.x","mapTo":"values"}]}`, ""),
			want: []string{"warning unknown_output edges[1].input[0].variable"},
		},
		{
			name: "outputs that cannot become numbers",
			schema: schemaOf(nilNode+`,{"id":"sub","function":"system/subworkflow"},`+sumNode,
				`{"id":"e1","from":"start","to":"sub","input":[{"source":"schema","value":"saved","mapTo":"schemaId"}]},`+
					`{"id":"e2","from":"sub","to":"sum","input":[{"source":"flow","variable":"sub.output","mapTo":"values"},`+
					`{"source":"flow","variable":"sub.status","mapTo":"values"}]}`, ""),
			want: []string{"warning input_type_mismatch edges[1].input[0].variable", "warning input_type_mismatch edges[1].input[1].variable"},
		},
		{
			name: "sub-workflow that is not saved",
			schema: schemaOf(nilNode+`,{"id":"sub","function":"system/subworkflow"}`,
				`{"id":"e1","from":"start","to":"sub","input":[{"source":"schema","value":"missing","mapTo":"schemaId"}]}`, ""),
			want: []string{"warning unknown_schema edges[0].input[0].value"},
		},
		{
			name: "agent that asks one that is not saved",
			schema: schemaOf(nilNode+`,{"id":"desk","function":"fuse/pkg/ai/agent"}`,
				`{"id":"e1","from":"start","to":"desk","input":[{"source":"schema","value":"hi","mapTo":"input"},{"source":"schema","value":[`+
					`{"schemaId":"saved","description":"x"},{"schemaId":"missing","description":"x"}],"mapTo":"agents"}]}`, ""),
			want: []string{"warning unknown_schema edges[0].input[1].value"},
		},
		// Conditions
		{name: "condition on true", schema: fromIf(`{"name":"yes","value":true}`)},
		{name: "expression", schema: fromIf(`{"name":"yes","type":"expression","expression":"output.result == true && start.total > 1"}`)},
		{name: "text instead of true", schema: fromIf(`{"name":"yes","value":"true"}`), want: []string{"warning invalid_condition edges[1].conditional.value"}},
		{name: "list as a value", schema: fromIf(`{"name":"yes","value":[1]}`), want: []string{"warning invalid_condition edges[1].conditional.value"}},
		{name: "unknown condition type", schema: fromIf(`{"name":"yes","type":"expr","value":true}`), want: []string{"warning invalid_condition edges[1].conditional.type"}},
		{name: "broken expression", schema: fromIf(`{"name":"yes","type":"expression","expression":"output.result =="}`), want: []string{"warning invalid_condition edges[1].conditional.expression"}},
		{name: "expression with an unknown name", schema: fromIf(`{"name":"yes","type":"expression","expression":"other.x == 1"}`), want: []string{"warning invalid_condition edges[1].conditional.expression"}},
		{
			name:   "condition after a node that has none",
			schema: schemaOf(nilNode+","+endNode, `{"id":"e1","from":"start","to":"end","conditional":{"name":"x","value":1}}`, ""),
			want:   []string{"warning condition_ignored edges[0].conditional"},
		},
		// Loops
		{
			name: "loop",
			schema: schemaOf(nilNode+","+loopNode+","+randNode+","+sumNode, toLoop+`,{"id":"e2","from":"loop","to":"rand","conditional":{"name":"each","value":"each"}},`+
				`{"id":"e3","from":"loop","to":"sum","conditional":{"name":"done","value":"done"},"input":[{"source":"flow","variable":"loop.results","mapTo":"values"}]}`, ""),
		},
		{
			name:   "loop without a body",
			schema: schemaOf(nilNode+","+loopNode+","+endNode, toLoop+`,{"id":"e2","from":"loop","to":"end","conditional":{"name":"done","value":"done"}}`, ""),
			want:   []string{"warning invalid_loop nodes[1]"},
		},
		{
			name: "wait first in a loop, and a fork",
			schema: schemaOf(nilNode+","+loopNode+`,{"id":"wait","function":"system/wait"},`+randNode+","+endNode, toLoop+
				`,{"id":"e2","from":"loop","to":"wait","conditional":{"name":"each","value":"each"}},{"id":"e3","from":"wait","to":"rand"},{"id":"e4","from":"wait","to":"end"}`, ""),
			want: []string{"warning invalid_loop edges[1].to", "warning invalid_loop nodes[2]"},
		},
		// Waits
		{
			name: "wait for a key",
			schema: schemaOf(nilNode+`,{"id":"wait","function":"system/wait"}`, `{"id":"e1","from":"start","to":"wait","input":[`+
				`{"source":"schema","value":"order:1","mapTo":"key"},{"source":"schema","value":"data.paid and data.total > 10","mapTo":"filter"}]}`, ""),
		},
		{
			name: "wait with an empty key and a filter that cannot be read",
			schema: schemaOf(nilNode+`,{"id":"wait","function":"system/wait"}`, `{"id":"e1","from":"start","to":"wait","input":[`+
				`{"source":"schema","value":" ","mapTo":"key"},{"source":"schema","value":"paid ==","mapTo":"filter"}]}`, ""),
			want: []string{"warning invalid_wait edges[0].input[0].value", "warning invalid_wait edges[0].input[1].value"},
		},
		// Undo
		{name: "undo", schema: withUndo(`{"function":"fuse/pkg/http/request","input":[` +
			`{"source":"schema","value":"https://example.com","mapTo":"host"},{"source":"flow","variable":"sum.sum","mapTo":"path"}]}`)},
		{name: "undo without a function", schema: withUndo(`{}`), want: []string{"error invalid_value nodes[1].undo.function"}},
		{name: "undo with an unknown function", schema: withUndo(`{"function":"system/nope"}`), want: []string{"error unknown_function nodes[1].undo.function"}},
		{name: "undo with a pause", schema: withUndo(`{"function":"system/sleep"}`),
			want: []string{"error invalid_undo nodes[1].undo.function", "warning missing_input nodes[1].undo"}},
		{name: "undo without a required input", schema: withUndo(`{"function":"fuse/pkg/logic/sum"}`), want: []string{"warning missing_input nodes[1].undo"}},
		{name: "undo with an unknown input", schema: withUndo(`{"function":"fuse/pkg/logic/sum","input":[` +
			`{"source":"schema","value":[1],"mapTo":"values"},{"source":"schema","value":1,"mapTo":"more"}]}`),
			want: []string{"warning unknown_input nodes[1].undo.input[1].mapTo"}},
		{name: "undo that reads a later step", schema: withUndo(`{"function":"fuse/pkg/logic/sum","input":[{"source":"flow","variable":"end.x","mapTo":"values"}]}`),
			want: []string{"warning output_not_ready nodes[1].undo.input[0].variable"}},
		{name: "undo with a sub-workflow that is not saved", schema: withUndo(`{"function":"system/subworkflow","input":[{"source":"schema","value":"lost","mapTo":"schemaId"}]}`),
			want: []string{"warning unknown_schema nodes[1].undo.input[0].value"}},
		// Triggers
		{name: "cron", schema: withTrigger(`{"type":"cron","cron":{"expression":"*/5 * * * *","timezone":"America/Sao_Paulo"}}`)},
		{name: "cron with seconds", schema: withTrigger(`{"type":"cron","cron":{"expression":"0 */5 * * * *"}}`), want: []string{"warning invalid_trigger triggerConfig.cron"}},
		{name: "cron with an unknown timezone", schema: withTrigger(`{"type":"cron","cron":{"expression":"* * * * *","timezone":"Mars/Base"}}`), want: []string{"warning invalid_trigger triggerConfig.cron"}},
		{name: "trigger without its settings", schema: withTrigger(`{"type":"email"}`), want: []string{"warning invalid_trigger triggerConfig.email"}},
		{name: "webhook path", schema: withTrigger(`{"type":"webhook","webhook":{"path":"orders"}}`), want: []string{"warning invalid_trigger triggerConfig.webhook.path"}},
		{name: "event filter", schema: withTrigger(`{"type":"event","event":{"eventType":"workflow.ended","filter":"total >"}}`), want: []string{"warning invalid_trigger triggerConfig.event.filter"}},
		{name: "event of a saved workflow", schema: withTrigger(`{"type":"event","event":{"eventType":"workflow.failed","workflows":["saved"]}}`)},
		{name: "event the engine does not have", schema: withTrigger(`{"type":"event","event":{"eventType":"order.paid"}}`), want: []string{"warning invalid_trigger triggerConfig.event.eventType"}},
		{name: "event of itself and of a workflow that is not saved", schema: withTrigger(`{"type":"event","event":{"eventType":"workflow.ended","workflows":["s","lost"]}}`),
			want: []string{"warning invalid_trigger triggerConfig.event.workflows", "warning unknown_schema triggerConfig.event.workflows[1]"}},
		{
			name: "queue settings", schema: withTrigger(`{"type":"queue","queue":{"driver":"pubsub"}}`),
			want: []string{"warning invalid_trigger triggerConfig.queue.project", "warning invalid_trigger triggerConfig.queue.subscription"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.ElementsMatch(t, tt.want, problemsOf(t, tt.schema))
		})
	}
}

func TestCheckSchema_InvalidJSONSaysWhere(t *testing.T) {
	problems, err := workflow.CheckSchema("s", []byte("{\n  \"id\": \"s\",\n  \"name\" 1\n}"), workflow.SchemaLookups{})

	require.NoError(t, err)
	require.Len(t, problems, 1)
	assert.Equal(t, workflow.ProblemInvalidJSON, problems[0].Code)
	assert.Contains(t, problems[0].Message, "line 3, column 10")
}

func TestCheckSchema_ErrorsFirstWithTheirNodeAndEdge(t *testing.T) {
	schema := schemaOf(nilNode+","+sumNode+`,{"id":"bad","function":"no/such"}`,
		`{"id":"e1","from":"start","to":"sum","input":[{"source":"schema","value":"abc","mapTo":"values"}]},{"id":"e2","from":"sum","to":"bad"}`, "")

	problems, err := workflow.CheckSchema("s", []byte(schema), schemaLookups())

	require.NoError(t, err)
	require.Len(t, problems, 2)
	assert.Equal(t, workflow.SeverityError, problems[0].Severity)
	assert.Equal(t, "bad", problems[0].Node)
	assert.Equal(t, workflow.SeverityWarning, problems[1].Severity)
	assert.Equal(t, "e1", problems[1].Edge)
}

func TestCheckSchema_FailedLookupIsNotAProblem(t *testing.T) {
	lookups := schemaLookups()
	broken := errors.New("database is down")
	lookups.SchemaExists = func(string) (bool, error) { return false, broken }
	schema := schemaOf(nilNode+`,{"id":"sub","function":"system/subworkflow"}`,
		`{"id":"e1","from":"start","to":"sub","input":[{"source":"schema","value":"x","mapTo":"schemaId"}]}`, "")

	_, err := workflow.CheckSchema("s", []byte(schema), lookups)

	assert.ErrorIs(t, err, broken)
}

func TestCheckSchema_InvalidA2AIsAnError(t *testing.T) {
	schema := schemaOf(nilNode+","+endNode, `{"id":"e1","from":"start","to":"end"}`,
		`,"a2a":{"enabled":true,"description":"d","output":"gone"}`)

	assert.Equal(t, []string{"error invalid_a2a a2a"}, problemsOf(t, schema))
}

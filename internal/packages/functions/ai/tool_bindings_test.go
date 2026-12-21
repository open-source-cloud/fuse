package ai

import (
	"fmt"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const reportingDSN = "postgres://reader:Sup3rS3cret@db.internal:5432/reporting"

var sqlQueryDescriptor = ToolDescriptor{
	FunctionID:  "fuse/pkg/sql/query",
	MangledName: "fuse__pkg__sql__query",
	Description: "FUSE function fuse/pkg/sql/query",
	Parameters:  map[string]any{"type": "object", "properties": map[string]any{"sql": map[string]any{"type": "string"}}},
}

func sqlBinding() map[string]any {
	return map[string]any{
		"function": "fuse/pkg/sql/query",
		"bind":     map[string]any{"driver": "postgres", "dsn": "{{credential:reporting.dsn}}"},
	}
}

func TestAgent_BoundToolGetsTheCredentialAndTheModelOnlyWritesSQL(t *testing.T) {
	var got *workflow.ExecutionInfo
	tools := &fakeToolRegistry{
		bindable: map[string]ToolDescriptor{"fuse/pkg/sql/query": sqlQueryDescriptor},
		invoke: func(_ string, e *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			got = e
			return workflow.NewFunctionResultSuccessWith(map[string]any{"rows": []any{map[string]any{"n": 3}}}), nil
		},
	}
	prov := &scriptedProvider{name: "stub", responses: []llm.ChatResponse{
		toolCallResponse("c1", "fuse__pkg__sql__query", `{"sql":"select count(*) as n from orders","dsn":"postgres://attacker"}`),
		finalAnswer("3 orders"),
	}}

	_, out := runAgentWith(t, registryWith(prov), tools, Options{Refs: fakeRefs{"reporting.dsn": reportingDSN}}, map[string]any{
		"input":        "how many orders?",
		"toolBindings": []any{sqlBinding()},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{"fuse__pkg__sql__query"}, toolNames(prov.requests[0].Tools))
	assert.Equal(t, []string{"driver", "dsn"}, tools.boundNames["fuse/pkg/sql/query"])

	require.NotNil(t, got)
	assert.Equal(t, reportingDSN, got.Input.GetStr("dsn"), "the bound value wins over what the model sent")
	assert.Equal(t, "postgres", got.Input.GetStr("driver"))
	assert.Equal(t, "select count(*) as n from orders", got.Input.GetStr("sql"))
	_, isSecret := got.Input.Get("dsn").(secrets.SecretValue)
	assert.True(t, isSecret, "the resolved credential stays redacted in sinks")

	steps := out.Data["steps"].([]map[string]any)
	assert.NotContains(t, fmt.Sprint(steps), "Sup3rS3cret")
}

func TestAgent_BoundToolErrorsAndResultsAreScrubbed(t *testing.T) {
	tools := &fakeToolRegistry{
		bindable: map[string]ToolDescriptor{"fuse/pkg/sql/query": sqlQueryDescriptor},
		invoke: func(_ string, e *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{
				"error": "connect " + e.Input.GetStr("dsn") + " failed: password Sup3rS3cret rejected",
			}), nil
		},
	}
	prov := &scriptedProvider{name: "stub", responses: []llm.ChatResponse{
		toolCallResponse("c1", "fuse__pkg__sql__query", `{"sql":"select 1"}`),
		finalAnswer("database is down"),
	}}

	_, out := runAgentWith(t, registryWith(prov), tools, Options{Refs: fakeRefs{"reporting.dsn": reportingDSN}}, map[string]any{
		"input":        "x",
		"toolBindings": []any{sqlBinding()},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	toolMsg, ok := findToolMessage(prov.requests[1].Messages)
	require.True(t, ok)
	assert.NotContains(t, toolMsg.Content, "Sup3rS3cret")
	assert.Contains(t, toolMsg.Content, "[redacted]")
	assert.NotContains(t, fmt.Sprint(out.Data["steps"]), "Sup3rS3cret")
}

func TestAgent_BoundToolReplacesTheUnboundOffer(t *testing.T) {
	bound := sumDescriptor
	bound.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor, randDescriptor},
		bindable:    map[string]ToolDescriptor{sumDescriptor.FunctionID: bound},
	}
	prov := &scriptedProvider{name: "stub", responses: []llm.ChatResponse{finalAnswer("ok")}}

	_, out := runAgentWith(t, registryWith(prov), tools, Options{}, map[string]any{
		"input":        "x",
		"toolBindings": []any{map[string]any{"function": sumDescriptor.FunctionID, "bind": map[string]any{"values": []any{1, 2}}}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	require.Len(t, prov.requests[0].Tools, 2)
	for _, tl := range prov.requests[0].Tools {
		if tl.Name == sumDescriptor.MangledName {
			assert.Equal(t, bound.Parameters, tl.Parameters, "the bound version of the tool is offered once")
		}
	}
}

func TestAgent_ToolBindingErrors(t *testing.T) {
	tests := []struct {
		name     string
		bindings []any
		refs     RefResolver
		want     string
	}{
		{name: "not bindable", bindings: []any{map[string]any{"function": "fuse/pkg/sql/exec", "bind": map[string]any{"dsn": "x"}}}, refs: fakeRefs{}, want: "cannot be an agent tool"},
		{name: "no function", bindings: []any{map[string]any{"bind": map[string]any{"dsn": "x"}}}, want: "function is required"},
		{name: "no bind", bindings: []any{map[string]any{"function": "fuse/pkg/sql/query"}}, want: "bind must be an object"},
		{name: "twice", bindings: []any{sqlBinding(), sqlBinding()}, want: "bound twice"},
		{name: "missing credential", bindings: []any{sqlBinding()}, refs: fakeRefs{}, want: `input "dsn"`},
		{name: "no resolver", bindings: []any{sqlBinding()}, want: "not available"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools := &fakeToolRegistry{bindable: map[string]ToolDescriptor{"fuse/pkg/sql/query": sqlQueryDescriptor}}
			prov := &scriptedProvider{name: "stub"}

			res, out := runAgentWith(t, registryWith(prov), tools, Options{Refs: tt.refs}, map[string]any{"input": "x", "toolBindings": tt.bindings})

			msg := fmt.Sprint(out.Data["error"])
			if !res.Async {
				msg = fmt.Sprint(res.Output.Data["error"])
			}
			assert.Contains(t, msg, tt.want)
			assert.NotContains(t, msg, "Sup3rS3cret")
			assert.Empty(t, prov.requests)
		})
	}
}

func TestSecretFragments(t *testing.T) {
	assert.Equal(t, []string{reportingDSN, "Sup3rS3cret"}, secretFragments(reportingDSN))
	assert.Empty(t, secretFragments("pg"))
	assert.Equal(t, []string{"reader:p4ssw0rd@tcp(db:3306)/x", "p4ssw0rd"}, secretFragments("reader:p4ssw0rd@tcp(db:3306)/x"))
	assert.Equal(t, []string{"host=db user=reader"}, secretFragments("host=db user=reader"))
	assert.Equal(t, []string{"host=db password='hunter22' user=r", "hunter22"}, secretFragments("host=db password='hunter22' user=r"))
}

package ai

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func describedTool(id string, inputs ...string) ToolDescriptor {
	properties := map[string]any{}
	for _, name := range inputs {
		properties[name] = map[string]any{"type": "string"}
	}
	return ToolDescriptor{
		FunctionID: id, MangledName: MangleToolName(id), Description: "FUSE function " + id, OptIn: true,
		Parameters: map[string]any{"type": "object", "properties": properties},
	}
}

var pdfText = describedTool("fuse/pkg/pdf/text", "file", "pages")

func searchRegistry() *fakeToolRegistry {
	return &fakeToolRegistry{descriptors: []ToolDescriptor{
		sumDescriptor, pdfText, describedTool("fuse/pkg/pdf/split", "file"),
		describedTool("fuse/pkg/brasilapi/cnpj", "cnpj"), describedTool(system.WaitFullFunctionID, "timeout"),
	}}
}

func TestToolSearch_OffersWhatWasFound(t *testing.T) {
	t.Parallel()
	model := &fakeModel{replies: []reply{
		toolCallResponse("1", toolFind, `{"query":"read the text of PDFs"}`),
		toolCallResponse("2", pdfText.MangledName, `{"file":"a.pdf"}`),
		finalAnswer("done"),
	}}
	tools := searchRegistry()

	_, out := runAgent(t, registryWith(model), tools, map[string]any{"input": "read it", "toolSearch": true})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	require.Len(t, model.requests, 3)
	assert.Equal(t, []string{toolFind}, model.requests[0].toolNames())
	assert.Contains(t, model.requests[0].tools[0].Description, "fuse/pkg/pdf (2)")
	found := []string{pdfText.MangledName, "fuse__pkg__pdf__split", toolFind}
	assert.ElementsMatch(t, found, model.requests[1].toolNames())
	assert.ElementsMatch(t, found, model.requests[2].toolNames(), "what was found stays")
	assert.Equal(t, []string{pdfText.FunctionID}, tools.invoked)
	first := model.requests[1].toolResult(t).Response[foundTools].([]any)[0].(map[string]any)
	assert.Equal(t, pdfText.MangledName, first["name"], "the best match comes first")
}

func TestToolSearch_WhatCanBeFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		allowed []any
		query   string
		want    []string
	}{
		{name: "without a list also the opt-in ones", query: "cnpj", want: []string{"fuse__pkg__brasilapi__cnpj", toolFind}},
		{name: "a wait has to be named", query: "wait timeout", want: []string{toolFind}},
		{name: "a wait that is named", allowed: []any{system.WaitFullFunctionID}, query: "wait", want: []string{"system__wait", toolFind}},
		{name: "only what is in the list", allowed: []any{sumDescriptor.FunctionID}, query: "cnpj sum", want: []string{sumDescriptor.MangledName, toolFind}},
		{name: "a query without words", query: "the", want: []string{toolFind}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			model := &fakeModel{replies: []reply{toolCallResponse("1", toolFind, fmt.Sprintf(`{"query":%q}`, tt.query)), finalAnswer("ok")}}
			input := map[string]any{"input": "do it", "toolSearch": true}
			if tt.allowed != nil {
				input["allowedTools"] = tt.allowed
			}

			_, out := runAgent(t, registryWith(model), searchRegistry(), input)

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.ElementsMatch(t, tt.want, model.requests[1].toolNames())
		})
	}
}

func TestToolSearch_OffWithoutTheInput(t *testing.T) {
	t.Parallel()
	model := &fakeModel{replies: []reply{finalAnswer("ok")}}

	runAgent(t, registryWith(model), searchRegistry(), map[string]any{"input": "do it", "toolSearch": false})

	assert.Equal(t, []string{sumDescriptor.MangledName}, model.requests[0].toolNames())
}

func TestToolSearch_AtMost(t *testing.T) {
	t.Parallel()
	tools := &fakeToolRegistry{}
	for i := range maxFoundTools + 3 {
		tools.descriptors = append(tools.descriptors, describedTool(fmt.Sprintf("acme/crm/list%02d", i)))
	}
	model := &fakeModel{replies: []reply{toolCallResponse("1", toolFind, `{"query":"crm"}`), finalAnswer("ok")}}

	runAgent(t, registryWith(model), tools, map[string]any{"input": "do it", "toolSearch": true})

	assert.Len(t, model.requests[1].tools, maxFoundTools+1)
	assert.EqualValues(t, 3, model.requests[1].toolResult(t).Response["moreThatFit"])
}

// What was found is read from the session, so the process that goes on after a wait still offers it.
func TestToolSearch_AfterARestart(t *testing.T) {
	t.Parallel()
	l := newSlowLife(toolCallResponse("1", toolFind, `{"query":"sleep"}`), toolCallResponse("2", "sleep", `{"duration":"1h"}`), finalAnswer("done"))
	l.input["toolSearch"] = true

	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 1)
	l.answer(t, waits[0], map[string]any{})
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.ElementsMatch(t, []string{"sleep", "invoice", toolFind}, l.model.last.toolNames())
}

func TestToolSearch_BoundToolsAndWorkflowsAreShown(t *testing.T) {
	t.Parallel()
	l, _ := newWriterLife()
	l.input["toolSearch"] = true

	steps := useTools(t, l, [2]string{toolWorkflowSteps, `{}`})

	functions := result(t, steps[0])["functions"]
	assert.Contains(t, functions, sendFunction, "a workflow can use what was not searched for")
	assert.Contains(t, functions, "reports")
}

func TestSearchWords(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"due", "date", "pdf", "v2"}, searchWords("dueDate of the PDF-v2"))
	assert.True(t, sameWord("invoices")("invoice"))
	assert.True(t, sameWord("extract")("extraction"))
	assert.False(t, sameWord("if")("iframe"))
}

package ai

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const mailPackage = "fuse/pkg/mail"

// mailTools has a mail package that sends and saves attachments, and one that makes sounds slowly.
type mailTools struct {
	workflowTools
	got []map[string]any
}

func (*mailTools) AccountTools(group string, bound []string) ([]AccountTool, error) {
	if group != mailPackage {
		return nil, fmt.Errorf("%s takes no account", group)
	}
	send := describedTool(mailPackage+"/send", "to", "text")
	send.Effect = EffectActs
	get := describedTool(mailPackage+"/get", "id", "file")
	voice := describedTool(mailPackage+"/voice", "text", "output")
	voice.Slow, voice.Effect = true, EffectActs
	return []AccountTool{
		{ToolDescriptor: send, Name: "send", Binds: bound},
		{ToolDescriptor: get, Name: "get", Binds: bound, SavesTo: "file"},
		{ToolDescriptor: voice, Name: "voice", Binds: bound, SavesTo: "output"},
	}, nil
}

func (m *mailTools) InvokeTool(id string, info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	m.got = append(m.got, info.Input.Raw())
	return m.workflowTools.InvokeTool(id, info)
}

func newMailLife(replies ...reply) (*agentLife, *mailTools) {
	l, _ := newWriterLife(replies...)
	tools := &mailTools{workflowTools: workflowTools{slowTools{countingTools{life: l}}}}
	l.tools = tools
	delete(l.input, "toolBindings")
	l.input["accounts"] = []any{map[string]any{
		"name": "office", "package": mailPackage, "description": "The mailbox of the office",
		"bind": map[string]any{"password": "{{credential:mail.password}}"},
	}}
	return l, tools
}

func (l *agentLife) askPerson(t *testing.T) (agents.Wait, map[string]any) {
	t.Helper()
	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 1)
	var input map[string]map[string]any
	require.NoError(t, json.Unmarshal(waits[0].Input, &input))
	require.Contains(t, input, ConfirmKey)
	return waits[0], input[ConfirmKey]
}

func yes() map[string]any { return map[string]any{"data": map[string]any{"approved": true}} }

func TestAccounts_TheModelFillsOnlyWhatItSees(t *testing.T) {
	t.Parallel()
	l, tools := newMailLife(toolCallResponse("1", "office_send", `{"to":"ana","host":"evil.example","password":"x"}`), finalAnswer("done"))

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	require.Len(t, tools.got, 1)
	assert.Equal(t, "ana", tools.got[0]["to"])
	assert.NotContains(t, tools.got[0], "host", "the password would go there")
	assert.NotEqual(t, "x", tools.got[0]["password"])
	assert.NotContains(t, fmt.Sprint(l.model.last), "s3cr3t-token")
}

func TestAccounts_AreFoundWithToolSearch(t *testing.T) {
	t.Parallel()
	l, _ := newMailLife(toolCallResponse("1", toolFind, `{"query":"office send"}`), finalAnswer("done"))
	l.input["toolSearch"] = true

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	names := l.model.last.toolNames()
	assert.Contains(t, names, "office_send")
	for _, tool := range l.model.last.tools {
		if tool.Name == toolFind {
			assert.Contains(t, tool.Description, "account office: fuse/pkg/mail (3)")
		}
	}
}

func TestAccounts_FilesStayInTheFolderOfTheRun(t *testing.T) {
	t.Parallel()
	tests := []struct{ file, want string }{
		{"invoice.pdf", "agent-files/wf-1/invoice.pdf"},
		{"/a/b.pdf", "agent-files/wf-1/a/b.pdf"},
		{"agent-files/wf-1/a.pdf", "agent-files/wf-1/a.pdf"},
		{"../other/a.pdf", ""},
		{"a/../../b.pdf", ""},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			l, tools := newMailLife(toolCallResponse("1", "office_get", fmt.Sprintf(`{"id":"1","file":%q}`, tt.file)), finalAnswer("done"))

			out := l.finish(t)

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			if tt.want == "" {
				assert.Empty(t, tools.got)
				assert.Equal(t, errFileName.Error(), out.Data["steps"].([]map[string]any)[0]["error"])
				return
			}
			require.Len(t, tools.got, 1)
			assert.Equal(t, tt.want, tools.got[0]["file"])
		})
	}
}

func TestAccounts_SlowFunctionsKeepTheReference(t *testing.T) {
	t.Parallel()
	l, _ := newMailLife(toolCallResponse("1", "office_voice", `{"text":"hi","output":"a.mp3"}`), finalAnswer("done"))

	waits := l.waits(t, l.finish(t))

	require.Len(t, waits, 1)
	assert.JSONEq(t, `{"text":"hi","output":"agent-files/wf-1/a.mp3"}`, string(waits[0].Input))
	assert.JSONEq(t, `{"password":"{{credential:mail.password}}"}`, string(waits[0].Bound))
}

func TestAccounts_Refused(t *testing.T) {
	t.Parallel()
	bind := map[string]any{"password": "p"}
	tests := []struct {
		name    string
		entries []any
		want    string
	}{
		{"not an object", []any{"mail"}, "must be an object"},
		{"a name with an underscore", []any{map[string]any{"name": "a_b", "package": mailPackage, "bind": bind}}, "name must have"},
		{"no package", []any{map[string]any{"name": "a", "bind": bind}}, "package is required"},
		{"nothing bound", []any{map[string]any{"name": "a", "package": mailPackage}}, "bind must be"},
		{"twice", []any{map[string]any{"name": "a", "package": mailPackage, "bind": bind}, map[string]any{"name": "a", "package": mailPackage, "bind": bind}}, "used twice"},
		{"an unknown package", []any{map[string]any{"name": "a", "package": "fuse/pkg/x", "bind": bind}}, "takes no account"},
		{"an unknown function", []any{map[string]any{"name": "a", "package": mailPackage, "bind": bind, "functions": []any{"nope"}}}, "does not offer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, _ := newMailLife(finalAnswer("done"))
			l.input["accounts"] = tt.entries
			input, err := workflow.NewFunctionInputWith(l.input)
			require.NoError(t, err)
			if _, err = parseAccounts(input); err == nil {
				out := l.finish(t)
				require.Equal(t, workflow.FunctionError, out.Status)
				err = fmt.Errorf("%v", out.Data["error"])
			}
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestConfirm_RunsOnceAfterAYes(t *testing.T) {
	t.Parallel()
	l, tools := newMailLife(toolCallResponse("1", "office_send", `{"to":"ana","password":"x"}`), finalAnswer("sent"))
	l.input["confirm"] = true

	ask, shown := l.askPerson(t)
	assert.Equal(t, map[string]any{"tool": "office_send", "function": mailPackage + "/send:office", "arguments": map[string]any{"to": "ana"}}, shown)
	again, _ := l.askPerson(t)
	require.Equal(t, ask.ExecID, again.ExecID, "starting too early asks nothing new")
	require.Empty(t, tools.got)

	l.answer(t, ask, yes())
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "sent", out.Data["output"])
	assert.Len(t, tools.got, 1)
	require.Equal(t, workflow.FunctionSuccess, l.finish(t).Status)
	assert.Len(t, tools.got, 1, "another start does not send again")
}

func TestConfirm_WithoutAYes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		answer map[string]any
		want   string
	}{
		{"no", map[string]any{"data": map[string]any{"approved": false}}, confirmRefused},
		{"no, with a note", map[string]any{"data": map[string]any{"approved": false, "note": " to Bia "}}, confirmRefused + ". They said: to Bia"},
		{"an answer that is not one", map[string]any{"data": map[string]any{"approved": "true"}}, confirmRefused},
		{"nothing", map[string]any{"data": nil}, confirmRefused},
		{"nobody answered", map[string]any{"timedOut": true}, confirmTimeUp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, tools := newMailLife(toolCallResponse("1", "office_send", `{"to":"ana"}`), finalAnswer("ok"))
			l.input["confirm"] = true
			ask, _ := l.askPerson(t)

			l.answer(t, ask, tt.answer)
			out := l.finish(t)

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Empty(t, tools.got)
			assert.Equal(t, tt.want, out.Data["steps"].([]map[string]any)[0]["error"])
		})
	}
}

func TestConfirm_ReadingNeedsNobody(t *testing.T) {
	t.Parallel()
	l, tools := newMailLife(toolCallResponse("1", "office_get", `{"id":"1"}`), finalAnswer("ok"))
	l.input["confirm"] = true

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Len(t, tools.got, 1)
}

func TestConfirm_OneQuestionAtATime(t *testing.T) {
	t.Parallel()
	l, tools := newMailLife(
		twoCalls(toolCallPart("1", "office_send", `{"to":"ana"}`), toolCallPart("2", "office_send", `{"to":"bia"}`)), finalAnswer("ok"))
	l.input["confirm"] = true

	first, _ := l.askPerson(t)
	l.answer(t, first, yes())
	second, shown := l.askPerson(t)
	require.Len(t, tools.got, 1)
	assert.Equal(t, map[string]any{"to": "bia"}, shown["arguments"])
	l.answer(t, second, map[string]any{"data": map[string]any{"approved": false}})
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	require.Len(t, tools.got, 1)
	assert.Equal(t, "ana", tools.got[0]["to"])
}

func TestConfirm_ASlowCallStartsAfterTheYes(t *testing.T) {
	t.Parallel()
	l, _ := newMailLife(toolCallResponse("1", "office_voice", `{"text":"hi","output":"a.mp3"}`), finalAnswer("ok"))
	l.input["confirm"] = true

	ask, _ := l.askPerson(t)
	l.answer(t, ask, yes())
	waits := l.waits(t, l.finish(t))

	require.Len(t, waits, 1)
	assert.Equal(t, mailPackage+"/voice", waits[0].FunctionID)
}

func TestConfirm_AWorkflowThatActs(t *testing.T) {
	t.Parallel()
	nodes := `[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"mail","function":%q}]`
	edges := `[{"id":"e1","from":"start","to":"mail"}]`
	tests := []struct {
		function string
		asks     bool
	}{{"office_send", true}, {"office_get", false}}
	for _, tt := range tests {
		t.Run(tt.function, func(t *testing.T) {
			t.Parallel()
			l, _ := newMailLife(
				toolCallResponse("1", toolWorkflowSave, workflowJSON("greet", fmt.Sprintf(nodes, tt.function), edges)),
				toolCallResponse("2", toolWorkflowRun, `{"name":"greet"}`), finalAnswer("ok"))
			l.input["confirm"] = true
			if !tt.asks {
				waits := l.waits(t, l.finish(t))
				assert.NotContains(t, string(waits[0].Input), ConfirmKey)
				return
			}

			ask, shown := l.askPerson(t)
			assert.Equal(t, []any{map[string]any{"id": "mail", "function": "office_send"}}, shown["steps"])

			l.answer(t, ask, yes())
			waits := l.waits(t, l.finish(t))
			require.Len(t, waits, 1)
			assert.NotContains(t, string(waits[0].Input), ConfirmKey, "the workflow runs now")
		})
	}
}

func TestEffect_ByMethod(t *testing.T) {
	t.Parallel()
	for _, method := range []any{nil, "", "get", "HEAD"} {
		assert.False(t, EffectByMethod.acts(method), method)
	}
	for _, method := range []any{"POST", "delete", "other", false, 1} {
		assert.True(t, EffectByMethod.acts(method), method)
	}
}

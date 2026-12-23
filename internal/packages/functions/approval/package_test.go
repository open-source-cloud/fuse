package approval_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/approval"
	approvalpkg "github.com/open-source-cloud/fuse/internal/packages/functions/approval"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var linkPattern = regexp.MustCompile(`https://fuse\.example\.com/base/approvals/([A-Za-z0-9_-]{43})`)

type fixture struct {
	store *repositories.MemoryApprovalRepository
	opts  approvalpkg.Options
	info  *workflow.ExecutionInfo
	sent  []map[string]any
	fail  map[string]bool // addresses that cannot be reached
}

func newFixture(t *testing.T, input map[string]any) *fixture {
	t.Helper()
	f := &fixture{store: repositories.NewMemoryApprovalRepository(), fail: map[string]bool{}}
	send := func(info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		to := info.Input.GetStr("to")
		if list, ok := info.Input.Get("to").([]any); ok {
			to, _ = list[0].(string)
		}
		if f.fail[to] {
			return workflow.NewFunctionResultError(errors.New("unreachable"))
		}
		f.sent = append(f.sent, info.Input.Raw())
		return workflow.NewFunctionResultSuccess(), nil
	}
	f.opts = approvalpkg.Options{
		Store: f.store, PublicURL: "https://fuse.example.com/base/",
		SendEmail: send, SendWhatsAppText: send, SendWhatsAppTemplate: send,
	}
	f.info = workflow.NewExecutionInfo(workflow.NewID(), workflow.NewExecID(1), "", withDefaults(t, input))
	return f
}

func withDefaults(t *testing.T, input map[string]any) *workflow.FunctionInput {
	t.Helper()
	args := map[string]any{
		"title": "Pay invoice 12", "approvers": "ana@example.com", "emailFrom": "fuse@example.com",
		"whatsappToken": "wa-token", "whatsappPhoneNumberId": "123",
	}
	for k, v := range input {
		args[k] = v
	}
	in, err := workflow.NewFunctionInputWith(args)
	require.NoError(t, err)
	return in
}

func (f *fixture) run(t *testing.T) workflow.FunctionResult {
	t.Helper()
	result, _ := approvalpkg.New(f.opts).Functions[0].Function(f.info)
	return result
}

func (f *fixture) approval(t *testing.T) *approval.Approval {
	t.Helper()
	a, err := f.store.FindByExec(f.info.WorkflowID.String(), f.info.ExecID.String())
	require.NoError(t, err)
	return a
}

func TestRequest_SendsEachPersonTheirOwnLinkAndWaits(t *testing.T) {
	f := newFixture(t, map[string]any{
		"message":   "Total <b>10</b>",
		"approvers": []any{"ana@example.com", map[string]any{"whatsapp": "+55 (41) 99999-9999", "name": "Bia"}, "ANA <ana@example.com>"},
		"language":  "pt-BR", "expiresIn": "24h",
		"emailPassword": secrets.NewSecretValue("mail-secret"),
	})

	result := f.run(t)

	assert.True(t, result.Async)
	require.Len(t, f.sent, 2, "a repeated address is asked once")
	email, whatsApp := f.sent[0], f.sent[1]
	emailLink := linkPattern.FindStringSubmatch(email["text"].(string))
	whatsAppLink := linkPattern.FindStringSubmatch(whatsApp["text"].(string))
	require.NotNil(t, emailLink)
	require.NotNil(t, whatsAppLink)
	assert.NotEqual(t, emailLink[1], whatsAppLink[1])
	assert.Equal(t, "Aprovação necessária: Pay invoice 12", email["subject"])
	assert.Equal(t, "mail-secret", email["password"])
	assert.Contains(t, email["html"], "Total &lt;b&gt;10&lt;/b&gt;", "the message is text, not markup")
	assert.Contains(t, email["html"], emailLink[0])
	assert.Equal(t, "5541999999999", whatsApp["to"])

	a := f.approval(t)
	assert.Equal(t, approval.StatusPending, a.Status)
	assert.Equal(t, approval.HashToken(emailLink[1]), a.Recipients[0].TokenHash)
	assert.Equal(t, "Bia", a.Recipients[1].Label())
	assert.Equal(t, 24*time.Hour, a.ExpiresAt.Sub(a.CreatedAt))
	assert.NotContains(t, result.Output.Data, "token")
}

func TestRequest_WhatsAppTemplateGetsTitleAndToken(t *testing.T) {
	f := newFixture(t, map[string]any{"approvers": "5541999999999", "whatsappTemplate": "approval", "whatsappTemplateLanguage": "pt_BR"})

	require.True(t, f.run(t).Async)

	require.Len(t, f.sent, 1)
	button := f.sent[0]["components"].([]any)[1].(map[string]any)
	token := button["parameters"].([]any)[0].(map[string]any)["text"].(string)
	assert.Equal(t, f.approval(t).Recipients[0].TokenHash, approval.HashToken(token))
	assert.Equal(t, "approval", f.sent[0]["template"])
	assert.Equal(t, "pt_BR", f.sent[0]["language"])
}

func TestRequest_LongMessageFitsWhatsApp(t *testing.T) {
	f := newFixture(t, map[string]any{"approvers": "5541999999999", "message": strings.Repeat("é", 9000)})

	require.True(t, f.run(t).Async)

	text := f.sent[0]["text"].(string)
	assert.LessOrEqual(t, len([]rune(text)), 4096)
	assert.Regexp(t, linkPattern, text)
}

func TestRequest_RunAgainAsksOnlyWhoWasNotReached(t *testing.T) {
	f := newFixture(t, map[string]any{"approvers": "ana@example.com, bia@example.com"})
	f.fail["bia@example.com"] = true
	require.True(t, f.run(t).Async, "one person reached is enough to wait")
	assert.Equal(t, "unreachable", f.approval(t).Recipients[1].Error)
	f.fail = map[string]bool{}

	require.True(t, f.run(t).Async)

	require.Len(t, f.sent, 2)
	assert.Equal(t, []any{"bia@example.com"}, f.sent[1]["to"])
}

func TestRequest_RunAgainReturnsTheAnswerAlreadyGiven(t *testing.T) {
	f := newFixture(t, nil)
	require.True(t, f.run(t).Async)
	_, err := f.store.Decide(f.approval(t).ID, 0, approval.StatusRejected, "no", time.Now())
	require.NoError(t, err)

	result := f.run(t)

	assert.False(t, result.Async)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, "rejected", result.Output.Data["decision"])
	assert.Len(t, f.sent, 1)
}

func TestRequest_FailsWhenNobodyIsReached(t *testing.T) {
	f := newFixture(t, nil)
	f.fail["ana@example.com"] = true

	result := f.run(t)

	assert.False(t, result.Async)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Contains(t, result.Output.Data["error"], "nobody could be notified")
}

func TestRequest_InvalidInputAsksNobody(t *testing.T) {
	tests := []struct {
		name      string
		input     map[string]any
		publicURL string
		want      string
	}{
		{"no title", map[string]any{"title": " \n"}, "", "title is required"},
		{"no approvers", map[string]any{"approvers": []any{}}, "", "approvers is required"},
		{"bad e-mail", map[string]any{"approvers": "ana@"}, "", "invalid approver e-mail"},
		{"bad phone", map[string]any{"approvers": "123"}, "", "invalid approver phone"},
		{"both channels in one", map[string]any{"approvers": []any{map[string]any{"email": "a@x.com", "whatsapp": "5541999999999"}}}, "", "not both"},
		{"too long to wait", map[string]any{"expiresIn": "721h"}, "", "expiresIn"},
		{"unknown onReject", map[string]any{"onReject": "ignore"}, "", "onReject"},
		{"unknown language", map[string]any{"language": "xx"}, "", "language"},
		{"no sender", map[string]any{"emailFrom": ""}, "", "emailFrom is required"},
		{"no whatsapp account", map[string]any{"approvers": "5541999999999", "whatsappToken": ""}, "", "whatsappToken is required"},
		{"no public address", nil, "-", "set PUBLIC_URL"},
		{"address without https", nil, "http://fuse.example.com", "must use https"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, tt.input)
			if tt.publicURL != "" {
				f.opts.PublicURL = strings.TrimPrefix(tt.publicURL, "-")
			}

			result := f.run(t)

			assert.Equal(t, workflow.FunctionError, result.Output.Status)
			assert.Contains(t, result.Output.Data["error"], tt.want)
			assert.Empty(t, f.sent)
		})
	}
}

func TestRequest_TitleCannotAddMailHeaders(t *testing.T) {
	f := newFixture(t, map[string]any{"title": "Pay\r\nBcc: x@example.com"})

	require.True(t, f.run(t).Async)

	assert.Equal(t, "Approval needed: Pay Bcc: x@example.com", f.sent[0]["subject"])
}

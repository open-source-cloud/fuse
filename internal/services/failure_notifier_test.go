package services

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const noticeSecret = "s3cr3t-value"

// fakePackages is a registry of its own, so a test never touches the global one.
type fakePackages struct {
	packages.Registry
	list map[string]*packages.LoadedPackage
}

func (f *fakePackages) Get(id string) (*packages.LoadedPackage, error) {
	if pkg, ok := f.list[id]; ok {
		return pkg, nil
	}
	return nil, packages.ErrLoadedPackageNotFound
}

func packagesOf(list ...*workflow.Package) *fakePackages {
	f := &fakePackages{list: map[string]*packages.LoadedPackage{}}
	for _, pkg := range list {
		f.list[pkg.ID] = packages.MapToRegistryPackage(pkg)
	}
	return f
}

type receivedRequest struct {
	path   string
	header http.Header
	body   string
}

// receiver is a local HTTP server that keeps what it gets and answers with status.
type receiver struct {
	*httptest.Server
	mu     sync.Mutex
	got    []receivedRequest
	status func(call int) int
}

func newReceiver(t *testing.T, status func(call int) int) *receiver {
	t.Helper()
	r := &receiver{status: status}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, receivedRequest{path: req.URL.Path, header: req.Header, body: string(body)})
		code := http.StatusOK
		if r.status != nil {
			code = r.status(len(r.got))
		}
		r.mu.Unlock()
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1},"messages":[{"id":"wamid.1"}]}`))
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) requests() []receivedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedRequest(nil), r.got...)
}

type noticeFixture struct {
	*DefaultFailureNotifier
	failures  *repositories.MemoryFailureRepository
	workflows repositories.WorkflowRepository
}

func newNoticeFixture(t *testing.T, defaultNotify string, registry packages.Registry) *noticeFixture {
	t.Helper()
	store := secrets.NewMemorySecretStore()
	require.NoError(t, store.Set(context.Background(), secrets.Scope{Environment: "prod"}, "hook-key", noticeSecret))
	f := &noticeFixture{failures: repositories.NewMemoryFailureRepository(), workflows: repositories.NewMemoryWorkflowRepository()}
	n, err := NewFailureNotifier(FailureNotifierOptions{
		Failures: f.failures, Workflows: f.workflows, Packages: registry, Secrets: store,
		DefaultNotify: defaultNotify, Environment: "prod", PublicURL: "https://fuse.example.com/",
	})
	require.NoError(t, err)
	n.retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	f.DefaultFailureNotifier = n
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	return f
}

// failed stores a workflow that ended in error. A nil onFailure leaves it to the default.
func (f *noticeFixture) failed(t *testing.T, onFailure *internalworkflow.OnFailureConfig, input map[string]any) *internalworkflow.Workflow {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "orders", Name: "Daily orders", OnFailure: onFailure,
		Nodes: []*internalworkflow.NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "end"}},
	})
	require.NoError(t, err)
	wf := internalworkflow.New(workflow.NewID(), graph, "prod")
	wf.SetTriggerInput(input)
	wf.Trigger()
	wf.SetState(internalworkflow.StateError)
	require.NoError(t, f.workflows.Save(wf))
	return wf
}

// notify records and sends the notices of wf, and waits until none is pending.
func (f *noticeFixture) notify(t *testing.T, wf *internalworkflow.Workflow, reason string) []failure.Notice {
	t.Helper()
	recorded, err := f.Record(wf, "pay", reason)
	require.NoError(t, err)
	require.True(t, recorded)
	f.Deliver(wf.ID())
	return f.settled(t, wf.ID())
}

func (f *noticeFixture) settled(t *testing.T, id workflow.ID) []failure.Notice {
	t.Helper()
	var notices []failure.Notice
	require.Eventually(t, func() bool {
		got, err := f.failures.FindByWorkflow(id.String())
		if err != nil {
			return false
		}
		notices = got.Notices
		for _, n := range notices {
			if n.Status == failure.StatusPending {
				return false
			}
		}
		return true
	}, 5*time.Second, 5*time.Millisecond)
	return notices
}

func toWebhook(input map[string]any) *internalworkflow.OnFailureConfig {
	return &internalworkflow.OnFailureConfig{Notify: []internalworkflow.FailureNotify{{Channel: internalworkflow.NotifyWebhook, Input: input}}}
}

func TestFailureNotifier_Webhook_DefaultPayload(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, toWebhook(map[string]any{
		"url": hook.URL + "/alerts", "headers": map[string]any{"Authorization": "Bearer {{secret:hook-key}}"},
	}), nil)

	notices := f.notify(t, wf, "card refused")

	assert.Equal(t, failure.StatusSent, notices[0].Status)
	assert.NotNil(t, notices[0].SentAt)
	require.Len(t, hook.requests(), 1)
	got := hook.requests()[0]
	assert.Equal(t, "/alerts", got.path)
	assert.Equal(t, "Bearer "+noticeSecret, got.header.Get("Authorization"))
	assert.Equal(t, "true", got.header.Get(FailureNoticeHeader))
	var payload map[string]string
	require.NoError(t, json.Unmarshal([]byte(got.body), &payload))
	assert.Equal(t, "workflow.failed", payload["event"])
	assert.Equal(t, wf.ID().String(), payload["workflowId"])
	assert.Equal(t, "orders", payload["schemaId"])
	assert.Equal(t, "Daily orders", payload["workflowName"])
	assert.Equal(t, "pay", payload["nodeId"])
	assert.Equal(t, "card refused", payload["error"])
	assert.Equal(t, "prod", payload["environment"])
	assert.Contains(t, payload["message"], "https://fuse.example.com/v1/workflows/"+wf.ID().String()+"/trace")
}

func TestFailureNotifier_Webhook_BodyNeverResolvesReferencesFromTheError(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, toWebhook(map[string]any{
		"url": hook.URL, "body": map[string]any{"text": "{{failure.workflowName}}: {{failure.error}}"},
	}), nil)

	f.notify(t, wf, `bad "value" {{secret:hook-key}} {{failure.title}}`)

	require.Len(t, hook.requests(), 1)
	assert.JSONEq(t, `{"text":"Daily orders: bad \"value\" {{secret:hook-key}} {{failure.title}}"}`, hook.requests()[0].body)
}

func TestFailureNotifier_TriesAgainAndSendsOnce(t *testing.T) {
	hook := newReceiver(t, func(call int) int {
		if call < 3 {
			return http.StatusBadGateway
		}
		return http.StatusOK
	})
	f := newNoticeFixture(t, "", packagesOf())

	notices := f.notify(t, f.failed(t, toWebhook(map[string]any{"url": hook.URL}), nil), "boom")

	assert.Equal(t, failure.StatusSent, notices[0].Status)
	assert.Equal(t, 3, notices[0].Attempts)
	assert.Empty(t, notices[0].Error)
	assert.Len(t, hook.requests(), 3)
}

func TestFailureNotifier_GivesUp(t *testing.T) {
	// A redirect counts as a failure too: the headers must not go to another address.
	for _, status := range []int{http.StatusInternalServerError, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			hook := newReceiver(t, func(int) int { return status })
			f := newNoticeFixture(t, "", packagesOf())

			notices := f.notify(t, f.failed(t, toWebhook(map[string]any{"url": hook.URL + "/in"}), nil), "boom")

			assert.Equal(t, failure.StatusFailed, notices[0].Status)
			assert.Equal(t, 3, notices[0].Attempts)
			assert.NotEmpty(t, notices[0].Error)
			require.Len(t, hook.requests(), 3)
			for _, r := range hook.requests() {
				assert.Equal(t, "/in", r.path)
			}
		})
	}
}

func TestFailureNotifier_ErrorHidesSecrets(t *testing.T) {
	f := newNoticeFixture(t, "", packagesOf(email.New(email.Options{})))
	wf := f.failed(t, &internalworkflow.OnFailureConfig{Notify: []internalworkflow.FailureNotify{
		{Channel: internalworkflow.NotifyWebhook, Input: map[string]any{"url": "http://127.0.0.1:1/literal-key/{{secret:hook-key}}"}},
		{Channel: internalworkflow.NotifyEmail, Input: map[string]any{"driver": "{{secret:hook-key}}", "from": "a@example.com", "to": "b@example.com"}},
	}}, nil)

	notices := f.notify(t, wf, "boom")

	for _, n := range notices {
		assert.Equal(t, failure.StatusFailed, n.Status)
		assert.NotEmpty(t, n.Error)
		assert.NotContains(t, n.Error, noticeSecret)
	}
	assert.NotContains(t, notices[0].Error, "literal-key", "the address of a webhook can be a key")
	assert.Contains(t, notices[1].Error, secrets.RedactedMarker)
}

func TestFailureNotifier_OnePerExecution(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, toWebhook(map[string]any{"url": hook.URL}), nil)
	f.notify(t, wf, "first")

	recorded, err := f.Record(wf, "pay", "second")
	require.NoError(t, err)
	f.Deliver(wf.ID())
	require.NoError(t, f.Stop(context.Background()))

	assert.False(t, recorded)
	assert.Len(t, hook.requests(), 1)
}

func TestFailureNotifier_TwoReplicasSendOnce(t *testing.T) {
	hook := newReceiver(t, nil)
	a, b := newNoticeFixture(t, "", packagesOf()), newNoticeFixture(t, "", packagesOf())
	b.Failures, b.Workflows = a.Failures, a.Workflows
	wf := a.failed(t, toWebhook(map[string]any{"url": hook.URL}), nil)
	recorded, err := a.Record(wf, "pay", "boom")
	require.NoError(t, err)
	require.True(t, recorded)

	a.Deliver(wf.ID())
	b.Deliver(wf.ID())
	a.settled(t, wf.ID())
	require.NoError(t, a.Stop(context.Background()))
	require.NoError(t, b.Stop(context.Background()))

	assert.Len(t, hook.requests(), 1)
}

func TestFailureNotifier_Start_SendsWhatAStoppedEngineLeft(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, toWebhook(map[string]any{"url": hook.URL}), nil)
	_, err := f.Record(wf, "pay", "boom")
	require.NoError(t, err)

	f.Start()

	assert.Equal(t, failure.StatusSent, f.settled(t, wf.ID())[0].Status)
	assert.Len(t, hook.requests(), 1)
}

func TestFailureNotifier_DefaultAndOwnList(t *testing.T) {
	fallback, own := newReceiver(t, nil), newReceiver(t, nil)
	f := newNoticeFixture(t, `[{"channel":"webhook","input":{"url":"`+fallback.URL+`","headers":{"X-Key":"{{secret:hook-key}}"}}}]`, packagesOf())

	f.notify(t, f.failed(t, nil, nil), "boom")
	f.notify(t, f.failed(t, toWebhook(map[string]any{"url": own.URL}), nil), "boom")
	off, err := f.Record(f.failed(t, &internalworkflow.OnFailureConfig{Notify: []internalworkflow.FailureNotify{}}, nil), "pay", "boom")
	require.NoError(t, err)

	assert.False(t, off, "an empty list turns the notices off")
	require.Len(t, fallback.requests(), 1)
	assert.Equal(t, noticeSecret, fallback.requests()[0].header.Get("X-Key"))
	assert.Len(t, own.requests(), 1)
}

func TestFailureNotifier_NobodyToTell(t *testing.T) {
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, nil, nil)

	recorded, err := f.Record(wf, "pay", "boom")

	require.NoError(t, err)
	assert.False(t, recorded)
	_, err = f.failures.FindByWorkflow(wf.ID().String())
	assert.ErrorIs(t, err, repositories.ErrFailureNotFound)
}

func TestFailureNotifier_WorkflowStartedByANoticeSendsNone(t *testing.T) {
	f := newNoticeFixture(t, `[{"channel":"webhook","input":{"url":"http://127.0.0.1:1"}}]`, packagesOf())
	wf := f.failed(t, nil, map[string]any{internalworkflow.FailureNoticeInputKey: true})

	recorded, err := f.Record(wf, "pay", "boom")

	require.NoError(t, err)
	assert.False(t, recorded)
}

func TestFailureNotifier_DestinationRemovedBeforeSending(t *testing.T) {
	f := newNoticeFixture(t, "", packagesOf())
	wf := f.failed(t, nil, nil)
	_, err := f.failures.Create(&failure.Failure{WorkflowID: wf.ID(), Error: "boom", FailedAt: time.Now(), Notices: []failure.Notice{
		{Channel: internalworkflow.NotifyEmail, Status: failure.StatusPending},
	}})
	require.NoError(t, err)

	f.Deliver(wf.ID())

	notice := f.settled(t, wf.ID())[0]
	assert.Equal(t, failure.StatusFailed, notice.Status)
	assert.Equal(t, 1, notice.Attempts, "trying again cannot help")
}

func TestNewFailureNotifier_InvalidDefault(t *testing.T) {
	for _, value := range []string{`{`, `[{"channel":"pager","input":{"token":"hunter2"}}]`, `[{"channel":"telegram","input":{"token":"hunter2"}}]`} {
		_, err := NewFailureNotifier(FailureNotifierOptions{DefaultNotify: value})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "FAILURE_NOTIFY")
		assert.NotContains(t, err.Error(), "hunter2")
	}
}

type mailbox struct {
	mu   sync.Mutex
	to   []string
	data string
}

func (m *mailbox) NewSession(*smtp.Conn) (smtp.Session, error) { return m, nil }
func (m *mailbox) Reset()                                      {}
func (m *mailbox) Logout() error                               { return nil }
func (m *mailbox) Mail(string, *smtp.MailOptions) error        { return nil }
func (m *mailbox) Rcpt(to string, _ *smtp.RcptOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.to = append(m.to, to)
	return nil
}
func (m *mailbox) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = string(raw)
	return err
}

func TestFailureNotifier_Email(t *testing.T) {
	box := &mailbox{}
	server := smtp.NewServer(box)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	f := newNoticeFixture(t, "", packagesOf(email.New(email.Options{})))
	wf := f.failed(t, &internalworkflow.OnFailureConfig{Notify: []internalworkflow.FailureNotify{{
		Channel: internalworkflow.NotifyEmail,
		Input: map[string]any{
			"host": "127.0.0.1", "port": float64(listener.Addr().(*net.TCPAddr).Port), "security": "none",
			"from": "fuse@example.com", "to": []any{"ana@example.com", "bia@example.com"},
			"subject": "[Fuse] {{failure.error}}",
		},
	}}}, nil)

	notices := f.notify(t, wf, "line one\nline two")

	require.Equal(t, failure.StatusSent, notices[0].Status, notices[0].Error)
	box.mu.Lock()
	defer box.mu.Unlock()
	assert.Equal(t, []string{"ana@example.com", "bia@example.com"}, box.to)
	assert.Contains(t, box.data, "Subject: [Fuse] line one line two\r\n")
	assert.Contains(t, box.data, "Workflow failed: Daily orders")
	assert.Contains(t, box.data, "Step: pay")
}

func TestFailureNotifier_ChatChannels(t *testing.T) {
	account := map[string]any{"token": "{{secret:hook-key}}", "phoneNumberId": "123", "to": "5541999990000"}
	with := func(extra map[string]any) map[string]any {
		input := map[string]any{}
		for _, m := range []map[string]any{account, extra} {
			for k, v := range m {
				input[k] = v
			}
		}
		return input
	}
	tests := []struct {
		name    string
		channel string
		input   map[string]any
		want    []string
	}{
		{name: "telegram", channel: internalworkflow.NotifyTelegram, input: map[string]any{"token": "{{secret:hook-key}}", "chatId": "42"}, want: []string{"42", "Workflow failed: Daily orders", "Error: a\\nb"}},
		{name: "whatsapp text", channel: internalworkflow.NotifyWhatsApp, input: with(nil), want: []string{"5541999990000", "Workflow failed: Daily orders"}},
		{name: "whatsapp template", channel: internalworkflow.NotifyWhatsApp, input: with(map[string]any{"template": "workflow_failed", "language": "en"}), want: []string{`"workflow_failed"`, `"Daily orders"`, `"a b"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newReceiver(t, nil)
			f := newNoticeFixture(t, "", packagesOf(telegram.NewWithAPI(nil, api.URL), whatsapp.New(whatsapp.Options{APIBase: api.URL})))
			wf := f.failed(t, &internalworkflow.OnFailureConfig{Notify: []internalworkflow.FailureNotify{{Channel: tt.channel, Input: tt.input}}}, nil)

			notices := f.notify(t, wf, "a\nb")

			require.Equal(t, failure.StatusSent, notices[0].Status, notices[0].Error)
			require.Len(t, api.requests(), 1)
			for _, want := range tt.want {
				assert.Contains(t, api.requests()[0].body, want)
			}
		})
	}
}

func TestFailureNotifier_Record_CutsALongError(t *testing.T) {
	f := newNoticeFixture(t, `[{"channel":"webhook","input":{"url":"http://127.0.0.1:1"}}]`, packagesOf())
	wf := f.failed(t, nil, nil)

	_, err := f.Record(wf, "pay", strings.Repeat("ã", maxFailureText+50))

	require.NoError(t, err)
	got, err := f.failures.FindByWorkflow(wf.ID().String())
	require.NoError(t, err)
	assert.Len(t, []rune(got.Error), maxFailureText)
}

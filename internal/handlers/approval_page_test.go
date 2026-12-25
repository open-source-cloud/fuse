package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type pageLog struct{ gen.Log }

func (pageLog) Info(string, ...any)    {}
func (pageLog) Warning(string, ...any) {}
func (pageLog) Error(string, ...any)   {}
func (pageLog) Debug(string, ...any)   {}

// pageProcess records what the handler sends to workflows.
type pageProcess struct {
	gen.Process
	sent []messaging.Message
	err  error
}

func (p *pageProcess) Log() gen.Log { return pageLog{} }
func (p *pageProcess) Send(_ any, message any) error {
	if p.err != nil {
		return p.err
	}
	p.sent = append(p.sent, message.(messaging.Message))
	return nil
}

type pageFixture struct {
	page      *ApprovalPageHandler
	process   *pageProcess
	approvals *repositories.MemoryApprovalRepository
	wf        *internalworkflow.Workflow
	approval  *approval.Approval
	tokens    []string
}

func newPageFixture(t *testing.T, expiresIn time.Duration) *pageFixture {
	t.Helper()
	graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	f := &pageFixture{
		process: &pageProcess{}, approvals: repositories.NewMemoryApprovalRepository(),
		wf: internalworkflow.New(workflow.NewID(), graph, ""),
	}
	f.wf.SetState(internalworkflow.StateSleeping)
	workflows := repositories.NewMemoryWorkflowRepository()
	require.NoError(t, workflows.Save(f.wf))
	now := time.Now()
	f.approval = &approval.Approval{
		ID: "a-1", WorkflowID: f.wf.ID(), ExecID: workflow.NewExecID(0), Title: "Pay <script>", Message: "10",
		Language: "en", FailOnReject: true, Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(expiresIn),
		Recipients: []approval.Recipient{
			{Position: 0, Channel: approval.ChannelEmail, Address: "ana@example.com", Name: "Ana"},
			{Position: 1, Channel: approval.ChannelEmail, Address: "bia@example.com"},
		},
	}
	_, err = f.approvals.Create(f.approval)
	require.NoError(t, err)
	for i := range f.approval.Recipients {
		token, hash := approval.NewToken()
		require.NoError(t, f.approvals.SetToken("a-1", i, hash))
		f.tokens = append(f.tokens, token)
	}
	f.page = NewApprovalPageHandlerFactory(f.approvals, workflows, nil).Factory().(*ApprovalPageHandler)
	f.page.Process = f.process
	return f
}

func (f *pageFixture) get(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/approvals/x", nil), map[string]string{"token": token})
	w := httptest.NewRecorder()
	require.NoError(t, f.page.HandleGet(gen.PID{}, w, r))
	return w
}

func (f *pageFixture) post(t *testing.T, token, decision, comment string) *httptest.ResponseRecorder {
	t.Helper()
	body := url.Values{"decision": {decision}, "comment": {comment}}.Encode()
	r := httptest.NewRequest(http.MethodPost, "/approvals/x", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	require.NoError(t, f.page.HandlePost(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"token": token})))
	return w
}

func (f *pageFixture) status(t *testing.T) approval.Status {
	t.Helper()
	a, err := f.approvals.FindByExec(f.wf.ID().String(), f.approval.ExecID.String())
	require.NoError(t, err)
	return a.Status
}

func TestApprovalPage_OpeningTheLinkDecidesNothing(t *testing.T) {
	f := newPageFixture(t, time.Hour)

	w := f.get(t, f.tokens[0])

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "<form")
	assert.Contains(t, w.Body.String(), "Pay &lt;script&gt;")
	assert.NotContains(t, w.Body.String(), f.tokens[0])
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.Equal(t, approval.StatusPending, f.status(t))
	assert.Empty(t, f.process.sent)
}

func TestApprovalPage_AnswerResumesTheWorkflow(t *testing.T) {
	f := newPageFixture(t, time.Hour)

	w := f.post(t, f.tokens[0], "reject", " too expensive\x00 ")

	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "<form")
	require.Len(t, f.process.sent, 1)
	result := f.process.sent[0].Args.(messaging.AsyncFunctionResultMessage)
	assert.Equal(t, f.approval.ExecID, result.ExecID)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, "rejected", result.Output.Data["decision"])
	assert.Equal(t, "too expensive", result.Output.Data["comment"])
	assert.Equal(t, "ana@example.com", result.Output.Data["decidedBy"])
}

func TestApprovalPage_FirstAnswerWins(t *testing.T) {
	f := newPageFixture(t, time.Hour)
	f.post(t, f.tokens[0], "approve", "")

	w := f.post(t, f.tokens[1], "reject", "")

	assert.Contains(t, w.Body.String(), "Approved")
	assert.Contains(t, w.Body.String(), "Answered by Ana.")
	assert.Equal(t, approval.StatusApproved, f.status(t))
	assert.Len(t, f.process.sent, 1)
}

func TestApprovalPage_AnswerCanBeSentAgainAfterAFailure(t *testing.T) {
	f := newPageFixture(t, time.Hour)
	f.process.err = errors.New("down")
	w := f.post(t, f.tokens[0], "approve", "")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "Please try again")
	assert.Contains(t, w.Body.String(), "<form")
	f.process.err = nil

	w = f.post(t, f.tokens[0], "approve", "")

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Len(t, f.process.sent, 1)
}

func TestApprovalPage_LinksThatNoLongerWork(t *testing.T) {
	t.Run("unknown token", func(t *testing.T) {
		f := newPageFixture(t, time.Hour)
		assert.Equal(t, http.StatusNotFound, f.get(t, "guess").Code)
		assert.Equal(t, http.StatusNotFound, f.post(t, "", "approve", "").Code)
	})
	t.Run("expired", func(t *testing.T) {
		f := newPageFixture(t, -time.Second)
		assert.Equal(t, http.StatusGone, f.get(t, f.tokens[0]).Code)
		assert.Equal(t, http.StatusGone, f.post(t, f.tokens[0], "approve", "").Code)
		assert.Equal(t, approval.StatusPending, f.status(t))
	})
	t.Run("workflow cancelled", func(t *testing.T) {
		f := newPageFixture(t, time.Hour)
		f.wf.SetState(internalworkflow.StateCancelled)
		assert.Equal(t, http.StatusGone, f.get(t, f.tokens[0]).Code)
		assert.Equal(t, http.StatusGone, f.post(t, f.tokens[0], "approve", "").Code)
		assert.Equal(t, approval.StatusPending, f.status(t))
	})
	t.Run("unknown decision", func(t *testing.T) {
		f := newPageFixture(t, time.Hour)
		f.post(t, f.tokens[0], "maybe", "")
		assert.Equal(t, approval.StatusPending, f.status(t))
		assert.Empty(t, f.process.sent)
	})
}

func TestAsyncFunctionResult_CannotAnswerAnApproval(t *testing.T) {
	f := newPageFixture(t, time.Hour)
	h := NewAsyncFunctionResultHandlerFactory(nil, f.approvals).Factory().(*AsyncFunctionHandler)
	h.Process = f.process
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"result":{"status":"success","data":{"approved":true}}}`))
	r = mux.SetURLVars(r, map[string]string{"workflowID": f.wf.ID().String(), "execID": f.approval.ExecID.String()})
	w := httptest.NewRecorder()

	require.NoError(t, h.HandlePost(gen.PID{}, w, r))

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Empty(t, f.process.sent)
}

// The framework's default for a method without a handler logs the address, which holds the token.
func TestApprovalPage_OtherMethodsAreRefusedWithoutLoggingTheLink(t *testing.T) {
	f := newPageFixture(t, time.Hour)
	for method, handle := range map[string]func(gen.PID, http.ResponseWriter, *http.Request) error{
		http.MethodPut: f.page.HandlePut, http.MethodPatch: f.page.HandlePatch,
		http.MethodDelete: f.page.HandleDelete, http.MethodOptions: f.page.HandleOptions,
	} {
		w := httptest.NewRecorder()

		require.NoError(t, handle(gen.PID{}, w, httptest.NewRequest(method, "/approvals/x", nil)))

		assert.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
	}
}

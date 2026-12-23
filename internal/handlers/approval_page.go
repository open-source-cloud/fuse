package handlers

import (
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// ApprovalPageHandler serves the page a person answers an approval on (ADR-0046). The token in
	// the address is a credential: it must never reach a log.
	ApprovalPageHandler struct {
		Handler
		approvals   repositories.ApprovalRepository
		workflows   repositories.WorkflowRepository
		signalStore repositories.SignalRepository
	}
	// ApprovalPageHandlerFactory is a factory for creating ApprovalPageHandler actors
	ApprovalPageHandlerFactory HandlerFactory[*ApprovalPageHandler]

	approvalPage struct {
		T        approval.Texts
		Title    string
		Message  string
		Heading  string // the outcome; empty while the person can still answer
		Detail   string
		Deadline string
		Form     bool
	}
)

const (
	// ApprovalPageHandlerName is the name of the ApprovalPageHandler actor
	ApprovalPageHandlerName = "approval_page_handler"
	// ApprovalPageHandlerPoolName is the name of the ApprovalPageHandler pool
	ApprovalPageHandlerPoolName = "approval_page_handler_pool"

	maxApprovalComment = 2000
	maxApprovalBody    = 32 << 10
)

// No script and no outside resource, so nothing on the page can leak the address.
var approvalPageTemplate = template.Must(template.New("approval").Parse(`<!DOCTYPE html>
<html lang="{{.T.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .Heading}}{{.Heading}}{{else}}{{.Title}}{{end}}</title>
<style>
:root{color-scheme:light dark;--bg:#f5f5f4;--card:#fff;--ink:#1c1917;--soft:#57534e;--line:#a8a29e;--ok:#166534}
@media (prefers-color-scheme:dark){:root{--bg:#1c1917;--card:#292524;--ink:#fafaf9;--soft:#d6d3d1;--line:#78716c;--ok:#15803d}}
*{box-sizing:border-box}
body{margin:0;padding:24px 16px;background:var(--bg);color:var(--ink);font:16px/1.5 system-ui,sans-serif}
main{max-width:560px;margin:0 auto;padding:28px 24px;background:var(--card);border-radius:8px}
h1{margin:0 0 16px;font-size:24px;line-height:1.3;overflow-wrap:anywhere}
p{margin:0 0 16px}
.message{white-space:pre-wrap;overflow-wrap:anywhere}
.soft{color:var(--soft);font-size:14px}
label{display:block;margin-bottom:6px}
textarea{width:100%;min-height:88px;padding:10px;font:inherit;color:inherit;background:transparent;border:1px solid var(--line);border-radius:6px}
.actions{display:flex;flex-wrap:wrap;gap:12px;margin:16px 0}
button{flex:1 1 140px;min-height:48px;padding:0 16px;font:inherit;font-weight:600;border-radius:6px;border:1px solid var(--line);background:transparent;color:inherit;cursor:pointer}
button[value=approve]{background:var(--ok);border-color:var(--ok);color:#fff}
:focus-visible{outline:3px solid #2563eb;outline-offset:2px}
</style>
</head>
<body>
<main>
{{if .Heading}}<h1 role="status">{{.Heading}}</h1>{{if .Title}}<p class="message">{{.Title}}</p>{{end}}{{if .Detail}}<p class="soft">{{.Detail}}</p>{{end}}{{end}}
{{if .Form}}{{if not .Heading}}<h1>{{.Title}}</h1>{{end}}
{{if .Message}}<p class="message">{{.Message}}</p>{{end}}
<form method="post">
<label for="comment">{{.T.Comment}}</label>
<textarea id="comment" name="comment" maxlength="2000"></textarea>
<div class="actions">
<button name="decision" value="approve">{{.T.Approve}}</button>
<button name="decision" value="reject">{{.T.Reject}}</button>
</div>
</form>
<p class="soft">{{.Deadline}}</p>{{end}}
</main>
</body>
</html>`))

// NewApprovalPageHandlerFactory creates a new ApprovalPageHandlerFactory
func NewApprovalPageHandlerFactory(
	approvals repositories.ApprovalRepository,
	workflows repositories.WorkflowRepository,
	signalStore repositories.SignalRepository,
) *ApprovalPageHandlerFactory {
	return &ApprovalPageHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ApprovalPageHandler{approvals: approvals, workflows: workflows, signalStore: signalStore}
		},
	}
}

// HandleGet shows the request. It changes nothing, because mail scanners and chat previews open
// links by themselves; only the form answers.
func (h *ApprovalPageHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	a, _, status := h.load(r)
	if a == nil {
		return h.sendProblem(w, r, status)
	}
	return h.sendCurrent(w, a)
}

// HandleHead answers like HandleGet; the server drops the body.
func (h *ApprovalPageHandler) HandleHead(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.HandleGet(from, w, r)
}

// The defaults for the other methods log the address, so they are replaced here.

// HandlePut answers that the method is not allowed.
func (h *ApprovalPageHandler) HandlePut(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	return h.methodNotAllowed(w)
}

// HandlePatch answers that the method is not allowed.
func (h *ApprovalPageHandler) HandlePatch(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	return h.methodNotAllowed(w)
}

// HandleDelete answers that the method is not allowed.
func (h *ApprovalPageHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	return h.methodNotAllowed(w)
}

// HandleOptions answers that the method is not allowed.
func (h *ApprovalPageHandler) HandleOptions(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	return h.methodNotAllowed(w)
}

func (h *ApprovalPageHandler) methodNotAllowed(w http.ResponseWriter) error {
	w.Header().Set("Allow", "GET, HEAD, POST")
	w.WriteHeader(http.StatusMethodNotAllowed)
	return nil
}

// HandlePost records the answer and resumes the workflow.
func (h *ApprovalPageHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	a, position, status := h.load(r)
	if a == nil {
		return h.sendProblem(w, r, status)
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxApprovalBody)
	decision, ok := map[string]approval.Status{
		"approve": approval.StatusApproved,
		"reject":  approval.StatusRejected,
	}[r.PostFormValue("decision")]
	if !ok {
		return h.sendCurrent(w, a)
	}

	active, err := h.workflowActive(a)
	if err != nil {
		return h.sendRetry(w, a, err)
	}
	if !active {
		return h.sendCurrent(w, a)
	}

	if a.Pending(time.Now()) {
		if _, err := h.approvals.Decide(a.ID, position, decision, approvalComment(r), time.Now().UTC()); err != nil {
			return h.sendRetry(w, a, err)
		}
		// Read it back: someone else may have answered first.
		answered, err := h.approvals.FindByExec(a.WorkflowID.String(), a.ExecID.String())
		if err != nil {
			return h.sendRetry(w, a, err)
		}
		a = answered
	}
	if a.Status != decision || a.DecidedBy == nil || *a.DecidedBy != position {
		return h.sendCurrent(w, a)
	}

	// A person who tries again after a failure gets here with the answer already stored, and the
	// workflow ignores a repeated result.
	sig, err := signals.NewAsyncResult(a.WorkflowID, a.ExecID, a.Output())
	if err == nil {
		_, err = deliverSignal(h, h.signalStore, sig)
	}
	if err != nil {
		return h.sendRetry(w, a, err)
	}
	h.Log().Info("approval %s of workflow %s was answered: %s", a.ID, a.WorkflowID, a.Status)
	t, _ := approval.TextsFor(a.Language)
	return h.send(w, http.StatusOK, approvalPage{T: t, Heading: outcomeText(t, a.Status), Title: a.Title, Detail: t.Recorded})
}

// load finds the approval of the token in the address. It returns the HTTP status to answer with
// when there is none.
func (h *ApprovalPageHandler) load(r *http.Request) (*approval.Approval, int, int) {
	token, err := h.GetPathParam(r, "token")
	if err != nil {
		return nil, 0, http.StatusNotFound
	}
	a, position, err := h.approvals.FindByTokenHash(approval.HashToken(token))
	if errors.Is(err, repositories.ErrApprovalNotFound) {
		return nil, 0, http.StatusNotFound
	}
	if err != nil {
		h.Log().Error("failed to load an approval: %s", err)
		return nil, 0, http.StatusInternalServerError
	}
	return a, position, http.StatusOK
}

// workflowActive reports whether the workflow can still use an answer.
func (h *ApprovalPageHandler) workflowActive(a *approval.Approval) (bool, error) {
	wf, err := h.workflows.Get(a.WorkflowID.String())
	if err != nil {
		return false, err
	}
	switch wf.State() {
	case workflow.StateFinished, workflow.StateError, workflow.StateCancelled:
		return false, nil
	}
	return true, nil
}

// sendCurrent shows where the approval stands now.
func (h *ApprovalPageHandler) sendCurrent(w http.ResponseWriter, a *approval.Approval) error {
	t, _ := approval.TextsFor(a.Language)
	page := approvalPage{T: t, Title: a.Title}
	switch {
	case a.Status == approval.StatusApproved || a.Status == approval.StatusRejected:
		page.Heading = outcomeText(t, a.Status)
		if by := a.Decider(); by != nil {
			page.Detail = strings.Replace(t.AnsweredBy, "%s", by.Label(), 1)
		}
		return h.send(w, http.StatusOK, page)
	case !a.Pending(time.Now()):
		page.Heading = t.Expired
		return h.send(w, http.StatusGone, page)
	}
	active, err := h.workflowActive(a)
	if err != nil {
		h.Log().Error("failed to load workflow %s of approval %s: %s", a.WorkflowID, a.ID, err)
		return h.sendForm(w, http.StatusOK, a, "")
	}
	if !active {
		page.Heading = t.Closed
		return h.send(w, http.StatusGone, page)
	}
	return h.sendForm(w, http.StatusOK, a, "")
}

func (h *ApprovalPageHandler) sendForm(w http.ResponseWriter, status int, a *approval.Approval, heading string) error {
	t, _ := approval.TextsFor(a.Language)
	return h.send(w, status, approvalPage{
		T: t, Heading: heading, Title: a.Title, Message: a.Message, Form: true,
		Deadline: t.Deadline(time.Until(a.ExpiresAt)),
	})
}

// sendRetry asks the person to answer again after a failure.
func (h *ApprovalPageHandler) sendRetry(w http.ResponseWriter, a *approval.Approval, cause error) error {
	h.Log().Error("failed to record an approval answer: %s", cause)
	t, _ := approval.TextsFor(a.Language)
	return h.sendForm(w, http.StatusInternalServerError, a, t.TryAgain)
}

// sendProblem answers a link that leads to no approval, in the language of the browser.
func (h *ApprovalPageHandler) sendProblem(w http.ResponseWriter, r *http.Request, status int) error {
	language := approval.LanguageEnglish
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Accept-Language")), "pt") {
		language = approval.LanguagePortuguese
	}
	t, _ := approval.TextsFor(language)
	heading := t.Invalid
	if status != http.StatusNotFound {
		heading = t.TryAgain
	}
	return h.send(w, status, approvalPage{T: t, Heading: heading})
}

func (h *ApprovalPageHandler) send(w http.ResponseWriter, status int, page approvalPage) error {
	var body strings.Builder
	if err := approvalPageTemplate.Execute(&body, page); err != nil {
		h.Log().Error("failed to render the approval page: %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		return nil
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Robots-Tag", "noindex, nofollow")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	w.WriteHeader(status)
	if _, err := w.Write([]byte(body.String())); err != nil {
		h.Log().Warning("failed to write the approval page: %s", err)
	}
	return nil
}

func outcomeText(t approval.Texts, status approval.Status) string {
	if status == approval.StatusApproved {
		return t.Approved
	}
	return t.Rejected
}

func approvalComment(r *http.Request) string {
	comment := []rune(strings.TrimSpace(approval.Clean(r.PostFormValue("comment"))))
	if len(comment) > maxApprovalComment {
		comment = comment[:maxApprovalComment]
	}
	return string(comment)
}

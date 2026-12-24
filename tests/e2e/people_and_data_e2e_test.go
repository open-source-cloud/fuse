//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/smtp"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests cover what reaches people and other systems: mail, approvals, schedules, failure
// notices and SQL. Mail goes to a server that delivers nothing. On top of the variables in
// feature_suite_e2e_test.go:
//
//	E2E_MAIL_URL         Mailpit's address as the test sees it
//	E2E_MAIL_ENGINE_HOST Mailpit's host as the engine sees it, "mail" by default
//	E2E_SMTP_ADDR        the engine's own SMTP receiver (EMAIL_SMTP_ADDR) as the test sees it
//	E2E_SQL_DSN          a MySQL database of a customer as the engine sees it, not the engine's own
//	E2E_REJECT_HTML=1    the bucket refuses HTML (OBJECT_STORE_S3_REJECT_HTML). Set it only when you
//	                     know that is on: the test tries to save a page

const (
	failed = "error"
	fnFail = "fuse/pkg/debug/fail"
)

// startSchema saves and triggers the schema, without waiting.
func startSchema(t *testing.T, schema fuse.Schema) string {
	t.Helper()
	c := featureClient(t)
	_, err := c.UpsertSchema(context.Background(), schema.ID, schema)
	require.NoError(t, err)
	started, err := c.TriggerWorkflow(context.Background(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)
	return started.WorkflowID
}

// waitTrace waits for the workflow to end with the status and returns its trace.
func waitTrace(t *testing.T, workflowID, status string) *fuse.ExecutionTrace {
	t.Helper()
	hc, base := RequireE2E(t)
	final, err := WaitForWorkflowTerminal(hc, base, workflowID, timeout)
	require.NoError(t, err)
	trace, err := featureClient(t).GetWorkflowTrace(context.Background(), workflowID)
	require.NoError(t, err)
	require.Equal(t, status, final.Status, "workflow %s: %s", workflowID, toJSON(t, trace.Steps))
	return trace
}

// newestRuns lists the executions of a schema that started after the given time.
func newestRuns(t *testing.T, schemaID string, since time.Time) []fuse.ExecutionSummary {
	t.Helper()
	page, err := featureClient(t).ListExecutions(context.Background(), schemaID, fuse.ListExecutionsOptions{Size: 100})
	require.NoError(t, err)
	var runs []fuse.ExecutionSummary
	for _, r := range page.Items {
		if r.CreatedAt.After(since) {
			runs = append(runs, r)
		}
	}
	return runs
}

// received returns the data the trigger gave to the workflow.
func received(t *testing.T, trace *fuse.ExecutionTrace) map[string]any {
	t.Helper()
	require.NotEmpty(t, trace.Steps)
	require.Equal(t, "start", trace.Steps[0].FunctionNodeID)
	return trace.Steps[0].Input
}

// mailbox reads what Mailpit received.
type mailbox struct{ url, engineHost string }

type message struct {
	ID          string
	Subject     string
	Text        string
	HTML        string
	Attachments []struct{ FileName string }
}

func requireMail(t *testing.T) mailbox {
	t.Helper()
	m := mailbox{url: requireEnv(t, "E2E_MAIL_URL"), engineHost: os.Getenv("E2E_MAIL_ENGINE_HOST")}
	if m.engineHost == "" {
		m.engineHost = "mail"
	}
	return m
}

// smtp are the inputs of a mail node that sends to the mailbox.
func (m mailbox) smtp(more inputs) inputs {
	in := inputs{"host": m.engineHost, "port": 1025, "security": "none", "from": "fuse@example.com"}
	for name, v := range more {
		in[name] = v
	}
	return in
}

func (m mailbox) get(t *testing.T, path string, out any) {
	t.Helper()
	// Not NewHTTPClient: the API key of the engine is not for this server.
	res, err := http.Get(m.url + path) //nolint:gosec,noctx // the address comes from whoever runs the test
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode, path)
	require.NoError(t, json.NewDecoder(res.Body).Decode(out))
}

// ids returns the ids of the messages sent to the address.
func (m mailbox) ids(t *testing.T, to string) []string {
	t.Helper()
	var found struct{ Messages []struct{ ID string } }
	m.get(t, "/api/v1/search?query="+url.QueryEscape(`to:"`+to+`"`), &found)
	all := make([]string, 0, len(found.Messages))
	for _, msg := range found.Messages {
		all = append(all, msg.ID)
	}
	return all
}

// only waits for the one message sent to the address.
func (m mailbox) only(t *testing.T, to string) message {
	t.Helper()
	var ids []string
	require.Eventually(t, func() bool { ids = m.ids(t, to); return len(ids) > 0 }, timeout, 300*time.Millisecond, "no mail for %s", to)
	require.Len(t, ids, 1)
	var msg message
	m.get(t, "/api/v1/message/"+ids[0], &msg)
	return msg
}

// newAddress is an address no other run of the tests has used.
func newAddress(name string) string {
	return fmt.Sprintf("%s-%d@example.com", name, time.Now().UnixNano())
}

func TestE2E_feature_email_sendsAFileAsAttachment(t *testing.T) {
	t.Parallel()
	mail, to := requireMail(t), newAddress("ana")

	trace := run(t, chain("email",
		step{"pdf", "fuse/pkg/document/to-pdf", inputs{"markdown": "# Invoice", "output": "e2e/feature/mail.pdf"}},
		step{"send", "fuse/pkg/email/send", mail.smtp(inputs{
			"to": to, "subject": "Fatura de março", "text": "Olá, Ana", "attachments": []string{"e2e/feature/mail.pdf"},
		})},
	))

	assert.InDelta(t, 1, output(t, trace, "send")["recipients"], 0)
	got := mail.only(t, to)
	assert.Equal(t, "Fatura de março", got.Subject)
	assert.Equal(t, "Olá, Ana", strings.TrimSpace(got.Text))
	require.Len(t, got.Attachments, 1)
	assert.Equal(t, "mail.pdf", got.Attachments[0].FileName)
}

// A message sent twice, as a mail server does when it is not sure the first one arrived, starts
// one run. The route is read every 30 seconds, so the first tries can be refused.
func TestE2E_feature_emailTrigger_startsOneRunPerMessage(t *testing.T) {
	t.Parallel()
	addr := requireEnv(t, "E2E_SMTP_ADDR")
	const to = "e2e-orders@in.example.com"
	schema := chain("email-trigger", step{"next", fnNil, nil})
	schema.TriggerConfig = &fuse.TriggerConfig{Type: "email", Email: &fuse.EmailTrigger{Address: to}}
	_, err := featureClient(t).UpsertSchema(context.Background(), schema.ID, schema)
	require.NoError(t, err)
	since := time.Now().Add(-time.Second)
	raw := fmt.Sprintf("From: Bia <bia@example.com>\r\nTo: %s\r\nSubject: Order 42\r\nMessage-ID: <%d@example.com>\r\n\r\nTwo boxes\r\n",
		to, time.Now().UnixNano())
	send := func() error { return smtp.SendMail(addr, nil, "bia@example.com", []string{to}, []byte(raw)) }

	require.Error(t, smtp.SendMail(addr, nil, "bia@example.com", []string{"someone@example.com"}, []byte(raw)),
		"an address that no workflow claims is refused")
	require.Eventually(t, func() bool { return send() == nil }, timeout, time.Second)
	require.NoError(t, send())

	var runs []fuse.ExecutionSummary
	require.Eventually(t, func() bool { runs = newestRuns(t, schema.ID, since); return len(runs) > 0 }, timeout, 300*time.Millisecond)
	time.Sleep(2 * time.Second)
	runs = newestRuns(t, schema.ID, since)
	require.Len(t, runs, 1)
	in := received(t, waitTrace(t, runs[0].WorkflowID, finished))
	assert.Equal(t, "Order 42", in["subject"])
	assert.Equal(t, "bia@example.com", in["fromAddress"])
	assert.Equal(t, "Two boxes", strings.TrimSpace(fmt.Sprint(in["text"])))
}

var approvalLink = regexp.MustCompile(`https?://\S+/approvals/[\w-]+`)

// askSchema asks a person by mail, with a node for each answer.
func askSchema(id, to, onReject string, mail mailbox) fuse.Schema {
	s := chain(id)
	s.Nodes = append(s.Nodes, fuse.Node{ID: "ask", Function: "fuse/pkg/approval/request"},
		fuse.Node{ID: "yes", Function: fnNil}, fuse.Node{ID: "no", Function: fnNil})
	yes, no := edge("ask", "yes", nil), edge("ask", "no", nil)
	yes.Conditional = &fuse.EdgeCondition{Name: "approved", Value: true}
	no.Conditional = &fuse.EdgeCondition{Name: "approved", Value: false}
	s.Edges = append(s.Edges, edge("start", "ask", inputs{
		"title": "Pay invoice 1234", "approvers": []string{to}, "onReject": onReject, "expiresIn": "10m",
		"emailFrom": "fuse@example.com", "emailHost": mail.engineHost, "emailPort": 1025, "emailSecurity": "none",
	}), yes, no)
	return s
}

// answer opens the link of the message, as mail scanners do, and then presses a button.
func answer(t *testing.T, mail mailbox, workflowID, to, decision string) {
	t.Helper()
	link := approvalLink.FindString(mail.only(t, to).Text)
	require.NotEmpty(t, link)
	res, err := http.Get(link) //nolint:gosec,noctx // the engine under test wrote the link
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	list, err := featureClient(t).ListApprovals(context.Background(), workflowID)
	require.NoError(t, err)
	require.Len(t, list.Approvals, 1)
	require.Equal(t, "pending", list.Approvals[0].Status, "opening the link decides nothing")

	res, err = http.PostForm(link, url.Values{"decision": {decision}, "comment": {"seen by the test"}}) //nolint:gosec,noctx // same link
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
}

func TestE2E_feature_approval_theAnswerChoosesThePath(t *testing.T) {
	t.Parallel()
	mail := requireMail(t)
	tests := []struct {
		id, onReject, decision, want string
		wantYes, wantNo              int
	}{
		{"approve", "fail", "approve", finished, 1, 0},
		{"reject", "continue", "reject", finished, 0, 1},
		{"reject-fails", "fail", "reject", failed, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			to := newAddress("approver")
			id := startSchema(t, askSchema("approval-"+tt.id, to, tt.onReject, mail))

			answer(t, mail, id, to, tt.decision)

			trace := waitTrace(t, id, tt.want)
			assert.Len(t, outputs(trace, "yes"), tt.wantYes)
			assert.Len(t, outputs(trace, "no"), tt.wantNo)
			list, err := featureClient(t).ListApprovals(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, to, list.Approvals[0].DecidedBy)
			assert.Equal(t, "seen by the test", list.Approvals[0].Comment)
		})
	}
}

// Every node of the stack has the schedule, and each minute must still give one run. The schedule
// is taken away at the end, or it would go on for as long as the engine lives.
func TestE2E_feature_cron_runsOnceAMinute(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	schema := chain("cron", step{"next", fnNil, nil})
	idle := schema
	schema.TriggerConfig = &fuse.TriggerConfig{Type: "cron", Cron: &fuse.CronTrigger{
		Expression: "* * * * *", Timezone: "America/Sao_Paulo", Input: map[string]any{"report": "daily"},
	}}
	since := time.Now()
	_, err := c.UpsertSchema(context.Background(), schema.ID, schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := c.UpsertSchema(context.Background(), idle.ID, idle)
		assert.NoError(t, err)
	})

	// Up to 30 seconds until the schedule is read, then two whole minutes.
	var runs []fuse.ExecutionSummary
	require.Eventually(t, func() bool { runs = newestRuns(t, schema.ID, since); return len(runs) >= 2 }, 4*time.Minute, 2*time.Second)
	time.Sleep(3 * time.Second)
	runs = newestRuns(t, schema.ID, since)

	perMinute := map[string]int{}
	for _, r := range runs {
		perMinute[r.CreatedAt.Truncate(time.Minute).String()]++
		assert.Equal(t, "daily", received(t, waitTrace(t, r.WorkflowID, finished))["report"])
	}
	for minute, n := range perMinute {
		assert.Equal(t, 1, n, "runs at %s", minute)
	}
}

// A failed workflow tells a person by mail, and another workflow through a webhook. A second
// failure notice must not come from the workflow that the first one started.
func TestE2E_feature_failureNotice_goesByMailAndWebhook(t *testing.T) {
	t.Parallel()
	mail, self, to := requireMail(t), requireEnv(t, "E2E_A2A_SELF_URL"), newAddress("ops")
	c := featureClient(t)
	ticket := chain("failure-ticket", step{"broken", fnFail, inputs{"failCount": 1, "message": "card refused"}})
	ticket.TriggerConfig = &fuse.TriggerConfig{Type: "webhook", Webhook: &fuse.WebhookTrigger{Path: "/e2e-failure", Method: http.MethodPost}}
	ticket.OnFailure = &fuse.OnFailure{Notify: []fuse.FailureNotify{{Channel: "email", Input: mail.smtp(inputs{"to": "loop-" + to})}}}
	_, err := c.UpsertSchema(context.Background(), ticket.ID, ticket)
	require.NoError(t, err)

	since := time.Now().Add(-time.Second)
	schema := chain("failure", step{"broken", fnFail, inputs{"failCount": 1, "message": "card refused"}})
	schema.OnFailure = &fuse.OnFailure{Notify: []fuse.FailureNotify{
		{Channel: "email", Input: mail.smtp(inputs{"to": to})},
		{Channel: "webhook", Input: map[string]any{"url": self + "/v1/hooks/e2e-failure"}},
	}}
	id := startSchema(t, schema)
	waitTrace(t, id, failed)

	got := mail.only(t, to)
	assert.Contains(t, got.Subject, schema.Name)
	assert.Contains(t, got.Text, id)
	assert.Contains(t, got.Text, "card refused")
	require.Eventually(t, func() bool {
		status, err := c.GetWorkflow(context.Background(), id)
		require.NoError(t, err)
		for _, n := range status.FailureNotices {
			if n.Status != "sent" || n.Attempts != 1 {
				return false
			}
		}
		return len(status.FailureNotices) == 2
	}, timeout, 300*time.Millisecond)

	runs := newestRuns(t, ticket.ID, since)
	require.Len(t, runs, 1)
	body := received(t, waitTrace(t, runs[0].WorkflowID, failed))
	assert.Equal(t, "workflow.failed", body["event"])
	assert.Equal(t, id, body["workflowId"])
	assert.Equal(t, "broken", body["nodeId"])
	time.Sleep(2 * time.Second)
	assert.Empty(t, mail.ids(t, "loop-"+to), "a notice never causes another one")
}

func TestE2E_feature_sql_writesAndReadsACustomerDatabase(t *testing.T) {
	t.Parallel()
	db := inputs{"driver": "mysql", "dsn": requireEnv(t, "E2E_SQL_DSN")}
	statement := func(sql string, args ...any) inputs {
		return inputs{"driver": db["driver"], "dsn": db["dsn"], "sql": sql, "args": args}
	}

	trace := run(t, chain("sql",
		step{"drop", "fuse/pkg/sql/exec", statement("DROP TABLE IF EXISTS orders")},
		step{"create", "fuse/pkg/sql/exec", statement("CREATE TABLE orders (id INT PRIMARY KEY, customer VARCHAR(80), total DECIMAL(10,2))")},
		step{"insert", "fuse/pkg/sql/exec", statement("INSERT INTO orders VALUES (?, ?, ?), (?, ?, ?)", 1, "Ana'; DROP TABLE orders; --", "10.50", 2, "José", "20.00")},
		step{"query", "fuse/pkg/sql/query", statement("SELECT id, customer, total FROM orders WHERE id >= ? ORDER BY id", 1)},
	))

	assert.InDelta(t, 2, output(t, trace, "insert")["rowsAffected"], 0)
	rows, _ := output(t, trace, "query")["rows"].([]any)
	require.Len(t, rows, 2)
	first, _ := rows[0].(map[string]any)
	assert.Equal(t, "Ana'; DROP TABLE orders; --", first["customer"], "a value is never read as SQL")
	assert.Equal(t, "10.50", first["total"])
	second, _ := rows[1].(map[string]any)
	assert.Equal(t, "José", second["customer"])
}

func TestE2E_feature_sql_refusesWritesInAQueryAndTheEnginesDatabase(t *testing.T) {
	t.Parallel()
	dsn := requireEnv(t, "E2E_SQL_DSN")
	tests := []struct{ id, dsn, sql, want string }{
		{"write", dsn, "DELETE FROM orders", "sql/query only runs"},
		{"engine", strings.TrimSuffix(dsn, "/shop") + "/fuse", "SELECT 1", "own database"},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			schema := chain("sql-refuses-"+tt.id, step{"query", "fuse/pkg/sql/query", inputs{"driver": "mysql", "dsn": tt.dsn, "sql": tt.sql}})
			trace := waitTrace(t, startSchema(t, schema), failed)
			assert.Contains(t, toJSON(t, trace.Steps), tt.want)
		})
	}
}

// The engine reads one of its own pages: as text it goes to the next node, and as a file it is
// refused before it gets to the bucket.
func TestE2E_feature_html_isReadButNeverStored(t *testing.T) {
	t.Parallel()
	requireEnv(t, "E2E_REJECT_HTML")
	page := requireEnv(t, "E2E_A2A_SELF_URL") + "/docs/index.html"

	trace := waitTrace(t, startSchema(t, chain("html",
		step{"read", "fuse/pkg/http/download", inputs{"url": page, "asText": true}},
		step{"save", "fuse/pkg/http/download", inputs{"url": page, "file": "e2e/feature/page.txt"}},
	)), failed)

	assert.Contains(t, output(t, trace, "read")["text"], "<html")
	assert.Contains(t, toJSON(t, trace.Steps), "does not accept HTML")
}

func TestE2E_feature_validate_reportsProblemsAndSavesNothing(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	schema := chain("validate-only", step{"next", "fuse/pkg/debug/no-such-function", nil})

	res, err := c.ValidateSchema(context.Background(), schema.ID, schema)

	require.NoError(t, err)
	assert.False(t, res.Valid)
	assert.NotEmpty(t, res.Problems)
	_, err = c.GetSchema(context.Background(), schema.ID)
	assert.Error(t, err, "checking a workflow does not save it")
}

// With one run at a time per customer, two runs of a customer never overlap and another customer
// does not wait for them.
func TestE2E_feature_concurrencyKey_limitsEachCustomer(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	schema := chain("concurrency", step{"work", "system/sleep", inputs{"duration": "3s"}})
	schema.Concurrency = &fuse.Concurrency{Limit: 1, Key: "input.customer"}
	_, err := c.UpsertSchema(context.Background(), schema.ID, schema)
	require.NoError(t, err)
	customers := []string{"ana", "ana", "bia"}
	ids := make([]string, len(customers))
	for i, customer := range customers {
		started, err := c.TriggerWorkflow(context.Background(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID, Input: map[string]any{"customer": customer}})
		require.NoError(t, err)
		ids[i] = started.WorkflowID
	}

	work := make([]fuse.TraceStep, len(ids))
	for i, id := range ids {
		for _, s := range waitTrace(t, id, finished).Steps {
			if s.FunctionNodeID == "work" {
				work[i] = s
			}
		}
		require.NotNil(t, work[i].CompletedAt)
	}

	overlap := func(a, b fuse.TraceStep) bool {
		return a.StartedAt.Before(*b.CompletedAt) && b.StartedAt.Before(*a.CompletedAt)
	}
	assert.False(t, overlap(work[0], work[1]), "two runs of the same customer")
	assert.True(t, overlap(work[0], work[2]) || overlap(work[1], work[2]), "another customer does not wait")
}

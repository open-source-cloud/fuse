package email_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func run(t *testing.T, pkg *workflow.Package, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", StepKey: "step-key", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

// captured is one message received by the test SMTP server
type captured struct {
	from string
	to   []string
	data []byte
	user string
	pass string
}

type testBackend struct {
	mu   sync.Mutex
	msgs []captured
}

func (b *testBackend) NewSession(*smtp.Conn) (smtp.Session, error) { return &testSession{b: b}, nil }

type testSession struct {
	b   *testBackend
	cur captured
}

func (s *testSession) AuthMechanisms() []string { return []string{"PLAIN"} }
func (s *testSession) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, pass string) error {
		s.cur.user, s.cur.pass = user, pass
		return nil
	}), nil
}
func (s *testSession) Reset()        {}
func (s *testSession) Logout() error { return nil }
func (s *testSession) Mail(from string, _ *smtp.MailOptions) error {
	s.cur.from = from
	return nil
}
func (s *testSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.cur.to = append(s.cur.to, to)
	return nil
}
func (s *testSession) Data(r io.Reader) error {
	s.cur.data, _ = io.ReadAll(r)
	s.b.mu.Lock()
	s.b.msgs = append(s.b.msgs, s.cur)
	s.b.mu.Unlock()
	return nil
}

func startSMTP(t *testing.T) (*testBackend, string, int) {
	t.Helper()
	be := &testBackend{}
	srv := smtp.NewServer(be)
	srv.AllowInsecureAuth = true
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := l.Addr().(*net.TCPAddr)
	return be, addr.IP.String(), addr.Port
}

func TestSend_SMTPWithAttachmentAndHiddenBcc(t *testing.T) {
	// Arrange
	be, host, port := startSMTP(t)
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err := store.Put(context.Background(), "nf/123.pdf", []byte("%PDF-1.7"))
	require.NoError(t, err)
	pkg := email.New(email.Options{Files: store})

	// Act
	out := run(t, pkg, "send", map[string]any{
		"host": host, "port": port, "security": "none", "username": "user", "password": "pass",
		"from":        "Loja <pedidos@loja.com.br>",
		"to":          []any{"ana@cliente.com"},
		"cc":          "Bruno <bruno@cliente.com>",
		"bcc":         []any{"arquivo@loja.com.br"},
		"subject":     "Pedido nº 123",
		"text":        "Olá, segue a nota.",
		"html":        "<p>Olá, segue a nota.</p>",
		"attachments": []any{"nf/123.pdf"},
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, 3, out.Data["recipients"])
	require.Len(t, be.msgs, 1)
	msg := be.msgs[0]
	assert.Equal(t, "pedidos@loja.com.br", msg.from)
	assert.ElementsMatch(t, []string{"ana@cliente.com", "bruno@cliente.com", "arquivo@loja.com.br"}, msg.to)
	assert.Equal(t, "user", msg.user)
	assert.Equal(t, "step-key@loja.com.br", out.Data["messageId"], "the same when the step runs again")
	assert.NotContains(t, string(msg.data), "arquivo@loja.com.br")

	parsed := run(t, pkg, "parse", map[string]any{"raw": string(msg.data)})
	require.Equal(t, workflow.FunctionSuccess, parsed.Status, parsed.Data)
	assert.Equal(t, "Pedido nº 123", parsed.Data["subject"])
	assert.Equal(t, "pedidos@loja.com.br", parsed.Data["fromAddress"])
	assert.Equal(t, "Olá, segue a nota.", parsed.Data["text"])
	assert.Equal(t, "<p>Olá, segue a nota.</p>", parsed.Data["html"])
	assert.Equal(t, out.Data["messageId"], parsed.Data["messageId"])
	atts := parsed.Data["attachments"].([]any)
	require.Len(t, atts, 1)
	att := atts[0].(map[string]any)
	assert.Equal(t, "123.pdf", att["filename"])
	assert.Equal(t, "application/pdf", att["contentType"])
	saved, err := store.Get(context.Background(), att["file"].(string))
	require.NoError(t, err)
	assert.Equal(t, "%PDF-1.7", string(saved))
}

func TestSend_InputErrors(t *testing.T) {
	pkg := email.New(email.Options{})
	tests := []struct {
		name string
		data map[string]any
		want string
	}{
		{name: "no from", data: map[string]any{"to": "a@b.c", "text": "x"}, want: email.ErrFromRequired.Error()},
		{name: "no to", data: map[string]any{"from": "a@b.c", "text": "x"}, want: email.ErrNoRecipients.Error()},
		{name: "no body", data: map[string]any{"from": "a@b.c", "to": "d@e.f"}, want: email.ErrNoBody.Error()},
		{name: "bad address", data: map[string]any{"from": "a@b.c", "to": "not an address", "text": "x"}, want: "invalid address"},
		{name: "bad driver", data: map[string]any{"from": "a@b.c", "to": "d@e.f", "text": "x", "driver": "pigeon"}, want: "driver must be"},
		{name: "smtp without host", data: map[string]any{"from": "a@b.c", "to": "d@e.f", "text": "x"}, want: "host is required"},
		{name: "password without tls to a remote host", data: map[string]any{"from": "a@b.c", "to": "d@e.f", "text": "x",
			"host": "smtp.example.com", "security": "none", "username": "u", "password": "p"}, want: email.ErrPlainAuth.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, pkg, "send", tt.data)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}

func TestSend_Resend(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		assert.Equal(t, "step-key", r.Header.Get("Idempotency-Key"))
		assert.Equal(t, "/emails", r.URL.Path)
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"id":"re_123"}`)
	}))
	defer srv.Close()
	pkg := email.New(email.Options{ResendBase: srv.URL})

	out := run(t, pkg, "send", map[string]any{
		"driver": "resend", "apiKey": "re_key", "from": "Loja <oi@loja.com.br>", "to": "ana@x.com, bia@x.com",
		"bcc": "arq@loja.com.br", "subject": "Oi", "html": "<b>Oi</b>",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "re_123", out.Data["messageId"])
	assert.Equal(t, "Bearer re_key", auth)
	assert.Equal(t, []any{"ana@x.com", "bia@x.com"}, got["to"], "Resend refuses an address in brackets without a name")
	assert.Equal(t, []any{"arq@loja.com.br"}, got["bcc"])
	assert.Equal(t, `"Loja" <oi@loja.com.br>`, got["from"])
}

func TestSend_ResendError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"name":"validation_error","message":"The from domain is not verified"}`)
	}))
	defer srv.Close()
	pkg := email.New(email.Options{ResendBase: srv.URL})

	out := run(t, pkg, "send", map[string]any{"driver": "resend", "apiKey": "k", "from": "a@b.c", "to": "d@e.f", "text": "x"})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "The from domain is not verified")
}

func TestSend_CloudflareSendsRawMIME(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/accounts/ACC/email/sending/send_raw", r.URL.Path)
		assert.Equal(t, "Bearer cf-token", r.Header.Get("Authorization"))
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"success":true,"errors":[],"result":{"message_id":"cf-1","delivered":["ana@x.com"]}}`)
	}))
	defer srv.Close()
	pkg := email.New(email.Options{CloudflareBase: srv.URL, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }})

	out := run(t, pkg, "send", map[string]any{
		"driver": "cloudflare", "apiToken": "cf-token", "accountId": "ACC",
		"from": "oi@loja.com.br", "to": "ana@x.com", "bcc": "arq@loja.com.br", "subject": "Oi", "text": "Oi",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "cf-1", out.Data["messageId"])
	assert.Equal(t, []any{"ana@x.com", "arq@loja.com.br"}, got["recipients"])
	mime := got["mime_message"].(string)
	assert.Contains(t, mime, "Subject: Oi")
	assert.NotContains(t, mime, "arq@loja.com.br")
}

const latin1Message = "From: =?ISO-8859-1?Q?Jo=E3o?= <joao@cliente.com>\r\n" +
	"To: pedidos@loja.com.br\r\n" +
	"Subject: =?ISO-8859-1?Q?Or=E7amento?=\r\n" +
	"Date: Thu, 17 Dec 2026 10:00:00 -0300\r\n" +
	"Message-ID: <abc@cliente.com>\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=XYZ\r\n\r\n" +
	"--XYZ\r\n" +
	"Content-Type: text/plain; charset=ISO-8859-1\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
	"Pre=E7o do vaso?\r\n" +
	"--XYZ\r\n" +
	"Content-Type: text/csv\r\n" +
	"Content-Disposition: attachment; filename=\"../../itens.csv\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\n" +
	"cHJvZHV0bztxdGQKdmFzbzsy\r\n" +
	"--XYZ--\r\n"

func TestParse_CharsetAndSafeAttachmentName(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	pkg := email.New(email.Options{Files: files.New(objects)})

	out := run(t, pkg, "parse", map[string]any{"rawBase64": base64.StdEncoding.EncodeToString([]byte(latin1Message))})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "Orçamento", out.Data["subject"])
	assert.Equal(t, "joao@cliente.com", out.Data["fromAddress"])
	assert.Equal(t, []any{map[string]any{"name": "João", "address": "joao@cliente.com"}}, out.Data["from"])
	assert.Equal(t, "Preço do vaso?", strings.TrimSpace(out.Data["text"].(string)))
	assert.Equal(t, "abc@cliente.com", out.Data["messageId"])
	assert.Equal(t, "2026-12-17T13:00:00Z", out.Data["date"])
	att := out.Data["attachments"].([]any)[0].(map[string]any)
	assert.Equal(t, "itens.csv", att["filename"])
	assert.True(t, strings.HasPrefix(att["file"].(string), "email/"))
	assert.True(t, strings.HasSuffix(att["file"].(string), "/1/itens.csv"), att["file"])
	data, err := objects.Get(context.Background(), "files/"+att["file"].(string))
	require.NoError(t, err)
	assert.Equal(t, "produto;qtd\nvaso;2", string(data))
}

// refusingStore refuses HTML files, as the S3 store does when it is told to.
type refusingStore struct{ objectstore.ObjectStore }

func (s refusingStore) Put(ctx context.Context, key string, data []byte) error {
	if strings.HasSuffix(key, ".html") {
		return objectstore.ErrHTMLRefused
	}
	return s.ObjectStore.Put(ctx, key, data)
}

func TestParse_AttachmentRefusedAsHTML(t *testing.T) {
	// Arrange
	pkg := email.New(email.Options{Files: files.New(refusingStore{objectstore.NewMemoryObjectStore()})})
	raw := strings.ReplaceAll(latin1Message, "itens.csv", "itens.html")

	// Act
	out := run(t, pkg, "parse", map[string]any{"rawBase64": base64.StdEncoding.EncodeToString([]byte(raw))})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	att := out.Data["attachments"].([]any)[0].(map[string]any)
	assert.Equal(t, "itens.html", att["filename"])
	assert.Empty(t, att["file"])
}

func TestParse_NoMessage(t *testing.T) {
	out := run(t, email.New(email.Options{}), "parse", map[string]any{})

	assert.Equal(t, email.ErrNoMessage.Error(), out.Data["error"])
}

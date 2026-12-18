package whatsapp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	token   = "EAAG-test-token" //nolint:gosec // test value
	phoneID = "1055"
)

// fakeGraph answers Graph API calls by "METHOD /path" and records the requests.
type fakeGraph struct {
	mu       sync.Mutex
	srv      *httptest.Server
	replies  map[string]string
	status   map[string]int
	requests map[string]*http.Request
	bodies   map[string][]byte
}

func newFakeGraph(t *testing.T) *fakeGraph {
	t.Helper()
	g := &fakeGraph{replies: map[string]string{}, status: map[string]int{}, requests: map[string]*http.Request{}, bodies: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/"+whatsapp.DefaultAPIVersion)
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		g.mu.Lock()
		g.requests[key], g.bodies[key] = r, body
		reply, ok := g.replies[key]
		status := g.status[key]
		g.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"unexpected `+key+`","code":100}}`)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGraph) json(t *testing.T, key string) map[string]any {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	var m map[string]any
	require.NoError(t, json.Unmarshal(g.bodies[key], &m), key)
	return m
}

func run(t *testing.T, pkg *workflow.Package, fn string, data map[string]any, env string) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Environment: env, Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func account(extra map[string]any) map[string]any {
	m := map[string]any{"token": secrets.NewSecretValue(token), "phoneNumberId": phoneID, "to": "+5541999990000"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

const sent = `{"messaging_product":"whatsapp","contacts":[{"wa_id":"5541999990000"}],"messages":[{"id":"wamid.ABC"}]}`

func TestSendText_PostsMessageWithBearer(t *testing.T) {
	g := newFakeGraph(t)
	g.replies["POST /"+phoneID+"/messages"] = sent
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL})

	out := run(t, pkg, "send-text", account(map[string]any{"text": "Seu pedido saiu", "replyTo": "wamid.IN"}), "")

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "wamid.ABC", out.Data["messageId"])
	key := "POST /" + phoneID + "/messages"
	assert.Equal(t, "Bearer "+token, g.requests[key].Header.Get("Authorization"))
	body := g.json(t, key)
	assert.Equal(t, "5541999990000", body["to"])
	assert.Equal(t, "text", body["type"])
	assert.Equal(t, map[string]any{"body": "Seu pedido saiu", "preview_url": false}, body["text"])
	assert.Equal(t, map[string]any{"message_id": "wamid.IN"}, body["context"])
}

func TestSendTemplate_VariablesBecomeBodyParameters(t *testing.T) {
	g := newFakeGraph(t)
	g.replies["POST /"+phoneID+"/messages"] = sent
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL})

	out := run(t, pkg, "send-template", account(map[string]any{"template": "pedido_enviado", "variables": []any{"Ana", float64(42)}}), "")

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	tpl := g.json(t, "POST /"+phoneID+"/messages")["template"].(map[string]any)
	assert.Equal(t, "pedido_enviado", tpl["name"])
	assert.Equal(t, map[string]any{"code": "pt_BR"}, tpl["language"])
	assert.Equal(t, []any{map[string]any{"type": "body", "parameters": []any{
		map[string]any{"type": "text", "text": "Ana"}, map[string]any{"type": "text", "text": "42"},
	}}}, tpl["components"])
}

func TestSendInteractive_Buttons(t *testing.T) {
	g := newFakeGraph(t)
	g.replies["POST /"+phoneID+"/messages"] = sent
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL})

	out := run(t, pkg, "send-interactive", account(map[string]any{
		"body": "Confirma o pedido?", "buttons": []any{map[string]any{"id": "yes", "title": "Sim"}, map[string]any{"id": "no", "title": "Não"}},
	}), "")
	tooMany := run(t, pkg, "send-interactive", account(map[string]any{
		"body": "x", "buttons": []any{map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{}},
	}), "")

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	interactive := g.json(t, "POST /"+phoneID+"/messages")["interactive"].(map[string]any)
	assert.Equal(t, "button", interactive["type"])
	assert.Len(t, interactive["action"].(map[string]any)["buttons"], 2)
	assert.Equal(t, workflow.FunctionError, tooMany.Status)
}

func TestSendMedia_UploadsFileFromObjectStore(t *testing.T) {
	// Arrange
	g := newFakeGraph(t)
	g.replies["POST /"+phoneID+"/media"] = `{"id":"MEDIA1"}`
	g.replies["POST /"+phoneID+"/messages"] = sent
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err := store.Put(context.Background(), "nf/123.pdf", []byte("%PDF"))
	require.NoError(t, err)
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL, Files: store})

	// Act
	out := run(t, pkg, "send-media", account(map[string]any{"type": "document", "file": "nf/123.pdf", "caption": "Nota fiscal"}), "")

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	upload := g.requests["POST /"+phoneID+"/media"]
	require.NoError(t, upload.ParseMultipartForm(1<<20))
	assert.Equal(t, "whatsapp", upload.FormValue("messaging_product"))
	assert.Equal(t, "application/pdf", upload.FormValue("type"))
	assert.Equal(t, map[string]any{"id": "MEDIA1", "caption": "Nota fiscal", "filename": "123.pdf"},
		g.json(t, "POST /"+phoneID+"/messages")["document"])
}

func TestSend_ErrorsCarryCodeAndWindow(t *testing.T) {
	g := newFakeGraph(t)
	key := "POST /" + phoneID + "/messages"
	g.replies[key] = `{"error":{"message":"Re-engagement message","code":131047,"error_data":{"details":"More than 24 hours"}}}`
	g.status[key] = http.StatusBadRequest
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL})

	out := run(t, pkg, "send-text", account(map[string]any{"text": "oi"}), "")

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, 131047, out.Data["errorCode"])
	assert.Equal(t, true, out.Data["outsideWindow"])
	assert.Equal(t, false, out.Data["retryable"])
	assert.Contains(t, out.Data["error"], "send a template")

	g.replies[key] = `{"error":{"message":"Rate limit hit","code":130429}}`
	limited := run(t, pkg, "send-text", account(map[string]any{"text": "oi"}), "")
	assert.Equal(t, true, limited.Data["retryable"])
}

func TestSend_MissingAccount(t *testing.T) {
	pkg := whatsapp.New(whatsapp.Options{APIBase: "http://unused"})

	out := run(t, pkg, "send-text", map[string]any{"to": "1", "text": "x"}, "")

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "phoneNumberId")
}

func TestDownloadMedia_SavesToObjectStore(t *testing.T) {
	g := newFakeGraph(t)
	g.replies["GET /download/MEDIA9"] = "JPEGDATA"
	g.replies["GET /MEDIA9"] = `{"url":"` + g.srv.URL + `/` + whatsapp.DefaultAPIVersion + `/download/MEDIA9","mime_type":"image/jpeg"}`
	objects := objectstore.NewMemoryObjectStore()
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL, Files: files.New(objects)})

	out := run(t, pkg, "download-media", map[string]any{"token": token, "mediaId": "MEDIA9"}, "")

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "image/jpeg", out.Data["mimeType"])
	assert.Equal(t, "Bearer "+token, g.requests["GET /download/MEDIA9"].Header.Get("Authorization"))
	data, err := objects.Get(context.Background(), "files/"+out.Data["file"].(string))
	require.NoError(t, err)
	assert.Equal(t, "JPEGDATA", string(data))
}

// recordingSaver captures the credential connect saves.
type recordingSaver struct {
	cred   *workflow.Credential
	fields map[string]string
	env    string
}

func (r *recordingSaver) Save(cred *workflow.Credential, fields map[string]string, env string) (*workflow.Credential, error) {
	r.cred, r.fields, r.env = cred, fields, env
	return cred, nil
}

func TestConnect_EmbeddedSignupSavesCredential(t *testing.T) {
	// Arrange
	g := newFakeGraph(t)
	g.replies["GET /oauth/access_token"] = `{"access_token":"BUSINESS-TOKEN","token_type":"bearer"}`
	g.replies["GET /debug_token"] = `{"data":{"granular_scopes":[{"scope":"business_management","target_ids":["9"]},{"scope":"whatsapp_business_management","target_ids":["WABA1"]}]}}`
	g.replies["GET /WABA1/phone_numbers"] = `{"data":[{"id":"PHONE1","display_phone_number":"+55 41 3333-0000"}]}`
	g.replies["POST /WABA1/subscribed_apps"] = `{"success":true}`
	g.replies["POST /PHONE1/register"] = `{"success":true}`
	saver := &recordingSaver{}
	pkg := whatsapp.New(whatsapp.Options{APIBase: g.srv.URL, Credentials: saver})

	// Act
	out := run(t, pkg, "connect", map[string]any{
		"code": "CODE", "appId": "APP", "appSecret": secrets.NewSecretValue("APPSECRET"),
		"credentialId": "loja-whatsapp", "pin": "123456",
	}, "production")

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{"credentialId": "loja-whatsapp", "wabaId": "WABA1", "phoneNumberId": "PHONE1",
		"displayPhoneNumber": "+55 41 3333-0000"}, out.Data)
	exchange := g.requests["GET /oauth/access_token"].URL.Query()
	assert.Equal(t, "CODE", exchange.Get("code"))
	assert.Equal(t, "APP|APPSECRET", g.requests["GET /debug_token"].URL.Query().Get("access_token"))
	assert.Equal(t, "Bearer BUSINESS-TOKEN", g.requests["POST /WABA1/subscribed_apps"].Header.Get("Authorization"))
	assert.Equal(t, "123456", g.json(t, "POST /PHONE1/register")["pin"])
	assert.Equal(t, "production", saver.env)
	assert.Equal(t, "loja-whatsapp", saver.cred.ID)
	assert.Equal(t, map[string]string{"token": "BUSINESS-TOKEN", "wabaId": "WABA1", "phoneNumberId": "PHONE1", "appSecret": "APPSECRET"}, saver.fields)
}

func TestConnect_WithoutCredentialStore(t *testing.T) {
	pkg := whatsapp.New(whatsapp.Options{APIBase: "http://unused"})

	out := run(t, pkg, "connect", map[string]any{"code": "c", "appId": "a", "appSecret": "s"}, "")

	assert.Equal(t, whatsapp.ErrNoCredentialStore.Error(), out.Data["error"])
}

func TestPackage_Validates(t *testing.T) {
	pkg := whatsapp.New(whatsapp.Options{})

	require.NoError(t, pkg.Validate())
	assert.Len(t, pkg.Functions, 7)
}

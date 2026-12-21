package telegram_test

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
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const token = "123456:ABC-secret"

// upload is a multipart file the fake API received
type upload struct {
	name string
	data string
}

// fakeAPI records Bot API calls and answers with the reply for each method. Multipart forms are
// parsed inside the handler, so tests never touch a request the server still owns.
type fakeAPI struct {
	mu      sync.Mutex
	forms   map[string]map[string]string
	uploads map[string]map[string]upload
	bodies  map[string][]byte
	replies map[string]string
	files   map[string]string
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{forms: map[string]map[string]string{}, uploads: map[string]map[string]upload{}, bodies: map[string][]byte{}, replies: map[string]string{}, files: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/file/bot"+token+"/"); ok {
			_, _ = io.WriteString(w, f.files[path])
			return
		}
		method, ok := strings.CutPrefix(r.URL.Path, "/bot"+token+"/")
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
			return
		}
		form, uploads, body := readRequest(r)
		f.mu.Lock()
		f.forms[method] = form
		f.uploads[method] = uploads
		f.bodies[method] = body
		reply, ok := f.replies[method]
		f.mu.Unlock()
		if !ok {
			reply = `{"ok":true,"result":true}`
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// readRequest returns the form fields and files of a multipart request, or the raw body of any
// other request.
func readRequest(r *http.Request) (map[string]string, map[string]upload, []byte) {
	form := map[string]string{}
	uploads := map[string]upload{}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		body, _ := io.ReadAll(r.Body)
		return form, uploads, body
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return form, uploads, nil
	}
	for k, v := range r.MultipartForm.Value {
		form[k] = v[0]
	}
	for k, headers := range r.MultipartForm.File {
		file, err := headers[0].Open()
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(file)
		_ = file.Close()
		uploads[k] = upload{name: headers[0].Filename, data: string(data)}
	}
	return form, uploads, nil
}

func (f *fakeAPI) form(method string) (map[string]string, map[string]upload) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forms[method], f.uploads[method]
}

func (f *fakeAPI) jsonBody(t *testing.T, method string) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var m map[string]any
	require.NoError(t, json.Unmarshal(f.bodies[method], &m))
	return m
}

func run(t *testing.T, pkg *workflow.Package, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func TestSendMessage_PostsJSONWithKeyboard(t *testing.T) {
	// Arrange
	api, srv := newFakeAPI(t)
	api.replies["sendMessage"] = `{"ok":true,"result":{"message_id":42,"chat":{"id":-100}}}`
	pkg := telegram.NewWithAPI(nil, srv.URL)

	// Act
	out := run(t, pkg, "send-message", map[string]any{
		"token":              secrets.NewSecretValue(token),
		"chatId":             float64(-1001234567890),
		"text":               "*Pedido* recebido",
		"parseMode":          "MarkdownV2",
		"replyMarkup":        map[string]any{"inline_keyboard": []any{[]any{map[string]any{"text": "OK", "callback_data": "ok"}}}},
		"disableLinkPreview": true,
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.EqualValues(t, 42, out.Data["messageId"])
	body := api.jsonBody(t, "sendMessage")
	assert.EqualValues(t, -1001234567890, body["chat_id"])
	assert.Equal(t, "*Pedido* recebido", body["text"])
	assert.Equal(t, "MarkdownV2", body["parse_mode"])
	assert.NotNil(t, body["reply_markup"])
	assert.Equal(t, map[string]any{"is_disabled": true}, body["link_preview_options"])
}

func TestSendMessage_MissingInputs(t *testing.T) {
	_, srv := newFakeAPI(t)
	pkg := telegram.NewWithAPI(nil, srv.URL)

	noText := run(t, pkg, "send-message", map[string]any{"token": token, "chatId": 1})
	noToken := run(t, pkg, "send-message", map[string]any{"chatId": 1, "text": "hi"})

	assert.Equal(t, "text is required", noText.Data["error"])
	assert.Equal(t, telegram.ErrTokenRequired.Error(), noToken.Data["error"])
}

func TestSendPhoto_UploadsFromObjectStore(t *testing.T) {
	// Arrange
	api, srv := newFakeAPI(t)
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err := store.Put(context.Background(), "labels/pedido-7.png", []byte("PNGDATA"))
	require.NoError(t, err)
	pkg := telegram.NewWithAPI(store, srv.URL)

	// Act
	out := run(t, pkg, "send-photo", map[string]any{
		"token": token, "chatId": float64(7), "file": "labels/pedido-7.png", "caption": "Etiqueta",
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	form, uploads := api.form("sendPhoto")
	assert.Equal(t, "7", form["chat_id"])
	assert.Equal(t, "Etiqueta", form["caption"])
	assert.Equal(t, upload{name: "pedido-7.png", data: "PNGDATA"}, uploads["photo"])
}

func TestSendDocument_ByURLAndMissingMedia(t *testing.T) {
	api, srv := newFakeAPI(t)
	pkg := telegram.NewWithAPI(nil, srv.URL)

	byURL := run(t, pkg, "send-document", map[string]any{"token": token, "chatId": 7, "document": "https://example.com/nf.pdf"})
	missing := run(t, pkg, "send-document", map[string]any{"token": token, "chatId": 7})

	require.Equal(t, workflow.FunctionSuccess, byURL.Status, byURL.Data)
	assert.Equal(t, "https://example.com/nf.pdf", api.jsonBody(t, "sendDocument")["document"])
	assert.Equal(t, telegram.ErrMediaRequired.Error(), missing.Data["error"])
}

func TestCall_RateLimitCarriesRetryAfter(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.replies["sendMessage"] = `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`
	pkg := telegram.NewWithAPI(nil, srv.URL)

	out := run(t, pkg, "send-message", map[string]any{"token": token, "chatId": 1, "text": "hi"})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, 429, out.Data["errorCode"])
	assert.Equal(t, 7, out.Data["retryAfter"])
}

func TestCall_ErrorsNeverContainTheToken(t *testing.T) {
	pkg := telegram.NewWithAPI(nil, "http://127.0.0.1:1")

	out := run(t, pkg, "get-me", map[string]any{"token": token, "timeout": 2})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.NotContains(t, out.Data["error"], token)
	assert.NotContains(t, out.Data["error"], "ABC-secret")
}

func TestSetWebhook_GeneratesSecretToken(t *testing.T) {
	api, srv := newFakeAPI(t)
	pkg := telegram.NewWithAPI(nil, srv.URL)

	out := run(t, pkg, "set-webhook", map[string]any{
		"token": token, "url": "https://engine.example.com/v1/hooks/telegram/bot1",
		"allowedUpdates": []any{"message", "callback_query"},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	body := api.jsonBody(t, "setWebhook")
	assert.Equal(t, "https://engine.example.com/v1/hooks/telegram/bot1", body["url"])
	assert.Len(t, body["secret_token"], 48)
	assert.Equal(t, body["secret_token"], out.Data["secretToken"])
	assert.Equal(t, []any{"message", "callback_query"}, body["allowed_updates"])
}

func TestSetWebhook_SecretFromCredentialStaysRedacted(t *testing.T) {
	api, srv := newFakeAPI(t)
	pkg := telegram.NewWithAPI(nil, srv.URL)

	out := run(t, pkg, "set-webhook", map[string]any{
		"token": token, "url": "https://x/v1/hooks/tg", "secretToken": secrets.NewSecretValue("from-credential"),
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "from-credential", api.jsonBody(t, "setWebhook")["secret_token"])
	raw, _ := json.Marshal(out.Data)
	assert.NotContains(t, string(raw), "from-credential")
}

func TestGetUpdates_ReturnsNextOffset(t *testing.T) {
	api, srv := newFakeAPI(t)
	api.replies["getUpdates"] = `{"ok":true,"result":[{"update_id":10,"message":{"text":"oi"}},{"update_id":11,"callback_query":{"id":"c1"}}]}`
	pkg := telegram.NewWithAPI(nil, srv.URL)

	out := run(t, pkg, "get-updates", map[string]any{"token": token, "offset": 10, "wait": 99})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, 2, out.Data["count"])
	assert.Equal(t, 12, out.Data["nextOffset"])
	body := api.jsonBody(t, "getUpdates")
	assert.EqualValues(t, 50, body["timeout"])
	assert.EqualValues(t, 10, body["offset"])
}

func TestDownloadFile_SavesToObjectStore(t *testing.T) {
	// Arrange
	api, srv := newFakeAPI(t)
	api.replies["getFile"] = `{"ok":true,"result":{"file_id":"F","file_unique_id":"U1","file_path":"documents/file_3.pdf"}}`
	api.files["documents/file_3.pdf"] = "%PDF-1.7"
	objects := objectstore.NewMemoryObjectStore()
	pkg := telegram.NewWithAPI(files.New(objects), srv.URL)

	// Act
	out := run(t, pkg, "download-file", map[string]any{"token": token, "fileId": "F"})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "telegram/U1/file_3.pdf", out.Data["file"])
	data, err := objects.Get(context.Background(), "files/telegram/U1/file_3.pdf")
	require.NoError(t, err)
	assert.Equal(t, "%PDF-1.7", string(data))
}

func TestPackage_Validates(t *testing.T) {
	pkg := telegram.New(nil)

	require.NoError(t, pkg.Validate())
	assert.Len(t, pkg.Functions, 11)
}

func TestWebhookClient_SetAndDelete(t *testing.T) {
	var calls []string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer srv.Close()
	c := telegram.NewWebhookClient(srv.URL)

	require.NoError(t, c.SetWebhook(context.Background(), "123:ABC", "https://e.example/v1/hooks/tg", "sec_ret-1", []string{"message"}, true))
	assert.Equal(t, map[string]any{"url": "https://e.example/v1/hooks/tg", "secret_token": "sec_ret-1", "allowed_updates": []any{"message"}, "drop_pending_updates": true}, body)
	require.NoError(t, c.DeleteWebhook(context.Background(), "123:ABC"))
	assert.Equal(t, []string{"/bot123:ABC/setWebhook", "/bot123:ABC/deleteWebhook"}, calls)

	err := c.SetWebhook(context.Background(), "123:ABC", "https://e.example/x", "has space", nil, false)
	require.ErrorIs(t, err, telegram.ErrInvalidSecretToken)
}

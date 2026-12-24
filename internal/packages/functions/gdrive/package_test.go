package gdrive_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gdrive"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	folderType = "application/vnd.google-apps.folder"
	docType    = "application/vnd.google-apps.document"
)

// fakeDrive answers the Drive and token calls the package makes, and keeps the requests.
type fakeDrive struct {
	t        *testing.T
	files    []map[string]any // what a search returns
	content  string
	queries  []string
	requests []*http.Request
	uploads  []string // metadata + "|" + content type + "|" + content
	bodies   []string
	grants   []url.Values
	pageSize int
	store    *files.Store
	pkg      *workflow.Package
}

func newFakeDrive(t *testing.T) *fakeDrive {
	f := &fakeDrive{t: t, store: cloudtest.NewStore(), pageSize: 1000}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.pkg = gdrive.New(f.store, gdrive.Options{Endpoint: server.URL + "/drive/v3/", TokenURL: server.URL + "/token"})
	return f
}

func (f *fakeDrive) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		f.grants = append(f.grants, r.PostForm)
		_, _ = io.WriteString(w, `{"access_token":"at","token_type":"Bearer","expires_in":3600}`)
		return
	}
	assert.Equal(f.t, "Bearer at", r.Header.Get("Authorization"))
	f.requests = append(f.requests, r)
	switch {
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		f.uploads = append(f.uploads, readUpload(f.t, r))
		_, _ = io.WriteString(w, `{"id":"new","name":"saved","mimeType":"text/csv","size":"4","webViewLink":"https://drive/new"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files":
		f.search(w, r)
	case strings.HasSuffix(r.URL.Path, "/export"), r.URL.Query().Get("alt") == "media":
		_, _ = io.WriteString(w, f.content)
	case r.Method == http.MethodGet:
		for _, file := range f.files {
			if strings.HasSuffix(r.URL.Path, "/"+file["id"].(string)) {
				_ = json.NewEncoder(w).Encode(file)
				return
			}
		}
		http.Error(w, `{"error":{"code":404,"message":"File not found"}}`, http.StatusNotFound)
	default:
		body, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, strings.TrimSpace(string(body)))
		_, _ = io.WriteString(w, `{"id":"x","name":"n","mimeType":"text/plain"}`)
	}
}

func (f *fakeDrive) search(w http.ResponseWriter, r *http.Request) {
	f.queries = append(f.queries, r.URL.Query().Get("q"))
	start := 0
	_, _ = fmt.Sscan(r.URL.Query().Get("pageToken"), &start)
	end := min(start+f.pageSize, len(f.files))
	page := map[string]any{"files": f.files[start:end]}
	if end < len(f.files) {
		page["nextPageToken"] = fmt.Sprint(end)
	}
	_ = json.NewEncoder(w).Encode(page)
}

func readUpload(t *testing.T, r *http.Request) string {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	assert.NoError(t, err)
	parts := multipart.NewReader(r.Body, params["boundary"])
	var out []string
	for {
		part, err := parts.NextPart()
		if err != nil {
			return strings.Join(out, "|")
		}
		data, _ := io.ReadAll(part)
		if len(out) == 1 {
			out = append(out, part.Header.Get("Content-Type"))
		}
		out = append(out, strings.TrimSpace(string(data)))
	}
}

func (f *fakeDrive) run(fn string, data map[string]any) workflow.FunctionOutput {
	f.t.Helper()
	in := map[string]any{"clientId": "id", "clientSecret": "secret", "refreshToken": "refresh"}
	for k, v := range data {
		in[k] = v
	}
	return cloudtest.Run(f.t, f.pkg, fn, in)
}

func (f *fakeDrive) ok(fn string, data map[string]any) map[string]any {
	f.t.Helper()
	out := f.run(fn, data)
	require.Equal(f.t, workflow.FunctionSuccess, out.Status, out.Data)
	return out.Data
}

func (f *fakeDrive) fails(fn string, data map[string]any, want error) {
	f.t.Helper()
	out := f.run(fn, data)
	require.Equal(f.t, workflow.FunctionError, out.Status, out.Data)
	assert.Contains(f.t, out.Data["error"], want.Error())
}

func file(id, name, contentType string, size int) map[string]any {
	return map[string]any{"id": id, "name": name, "mimeType": contentType, "size": fmt.Sprint(size), "parents": []string{"old"}}
}

func TestList_EscapesTheSearchAndPages(t *testing.T) {
	f := newFakeDrive(t)
	f.pageSize = 2
	f.files = []map[string]any{file("1", "a", folderType, 0), file("2", "b", "text/csv", 5), file("3", "c", "text/csv", 5), file("4", "d", "text/csv", 5)}

	out := f.ok("list", map[string]any{"folderId": "F", "nameContains": `x' or name contains '\`, "limit": 3})

	assert.Equal(t, `'F' in parents and trashed = false and name contains 'x\' or name contains \'\\'`, f.queries[0])
	assert.Equal(t, "true", f.requests[0].URL.Query().Get("includeItemsFromAllDrives"))
	assert.Equal(t, 3, out["count"])
	assert.Equal(t, true, out["truncated"])
	entries := out["entries"].([]any)
	assert.Equal(t, "dir", entries[0].(map[string]any)["type"])
	assert.Equal(t, "2", entries[1].(map[string]any)["fileId"])
	assert.Equal(t, int64(5), entries[1].(map[string]any)["size"])

	assert.Equal(t, false, f.ok("list", map[string]any{"folderId": "F", "limit": 4})["truncated"])
	f.fails("list", nil, gdrive.ErrFolderIDRequired)
}

func TestGet_DownloadsAndExports(t *testing.T) {
	f := newFakeDrive(t)
	f.content = "a,b\n"
	f.files = []map[string]any{
		file("csv", "r.csv", "text/csv", 4), file("doc", "Contract", docType, 0), file("dir", "Folder", folderType, 0),
		file("form", "Form", "application/vnd.google-apps.form", 0), file("big", "big", "video/mp4", 2<<20), file("huge", "huge", "video/mp4", 101<<20),
	}

	out := f.ok("get", map[string]any{"fileId": "csv", "file": "in/r.csv"})
	assert.Equal(t, "in/r.csv", out["file"])
	assert.Equal(t, "text/csv", out["contentType"])
	saved, err := f.store.Get(context.Background(), "in/r.csv")
	require.NoError(t, err)
	assert.Equal(t, "a,b\n", string(saved))

	assert.Equal(t, "a,b\n", f.ok("get", map[string]any{"fileId": "csv"})["content"])

	f.ok("get", map[string]any{"fileId": "doc"})
	last := f.requests[len(f.requests)-1].URL
	assert.Contains(t, last.Path, "/export")
	assert.Contains(t, last.Query().Get("mimeType"), "wordprocessingml")
	assert.Equal(t, "application/pdf", f.ok("get", map[string]any{"fileId": "doc", "exportAs": "pdf"})["contentType"])

	f.fails("get", map[string]any{"fileId": "form"}, gdrive.ErrNoExport)
	f.fails("get", map[string]any{"fileId": "dir"}, gdrive.ErrIsFolder)
	f.fails("get", map[string]any{"fileId": "big"}, gdrive.ErrTooLargeInline)
	f.fails("get", map[string]any{"fileId": "huge", "file": "x"}, gdrive.ErrTooLarge)
	f.fails("get", map[string]any{"fileId": "csv", "file": "../x"}, files.ErrInvalidKey)

	f.content = strings.Repeat("x", 2<<20) // an export does not say its size up front
	f.fails("get", map[string]any{"fileId": "doc"}, gdrive.ErrTooLargeInline)
}

func TestPut_NeedsOverwriteToReplace(t *testing.T) {
	f := newFakeDrive(t)
	in := map[string]any{"folderId": "F", "name": "r.csv", "content": "a,b"}

	out := f.ok("put", in)
	assert.Equal(t, "new", out["fileId"])
	assert.Equal(t, "https://drive/new", out["link"])
	assert.Contains(t, f.uploads[0], `"parents":["F"]`)
	assert.Contains(t, f.uploads[0], "text/csv")
	assert.True(t, strings.HasSuffix(f.uploads[0], "|a,b"), f.uploads[0])

	f.files = []map[string]any{file("old-id", "r.csv", "text/csv", 1)}
	f.fails("put", in, gdrive.ErrExists)
	assert.Len(t, f.uploads, 1)

	in["overwrite"] = true
	f.ok("put", in)
	last := f.requests[len(f.requests)-1]
	assert.Equal(t, http.MethodPatch, last.Method)
	assert.True(t, strings.HasSuffix(last.URL.Path, "/old-id"))

	f.files = append(f.files, file("copy", "r.csv", "text/csv", 1))
	f.fails("put", in, gdrive.ErrAmbiguous)
	assert.Len(t, f.uploads, 2)
}

func TestMove_ReplacesTheParent(t *testing.T) {
	f := newFakeDrive(t)
	f.files = []map[string]any{file("x", "n", "text/plain", 1)}

	f.ok("move", map[string]any{"fileId": "x", "folderId": "done", "name": "new name"})

	query := f.requests[len(f.requests)-1].URL.Query()
	assert.Equal(t, "done", query.Get("addParents"))
	assert.Equal(t, "old", query.Get("removeParents"))
	assert.JSONEq(t, `{"name":"new name"}`, f.bodies[0])
	f.fails("move", map[string]any{"fileId": "x"}, gdrive.ErrNothingToMove)
}

func TestCreateFolder_ReusesAnExistingOne(t *testing.T) {
	f := newFakeDrive(t)
	assert.Equal(t, true, f.ok("create-folder", map[string]any{"folderId": "F", "name": "2026"})["created"])
	assert.Contains(t, f.bodies[0], folderType)

	f.files = []map[string]any{file("have", "2026", folderType, 0)}
	out := f.ok("create-folder", map[string]any{"folderId": "F", "name": "2026"})
	assert.Equal(t, false, out["created"])
	assert.Equal(t, "have", out["folderId"])
	assert.Len(t, f.bodies, 1)
}

func TestTrash_DoesNotDelete(t *testing.T) {
	f := newFakeDrive(t)
	f.ok("trash", map[string]any{"fileId": "x"})
	assert.Equal(t, http.MethodPatch, f.requests[0].Method)
	assert.JSONEq(t, `{"trashed":true}`, f.bodies[0])
}

func serviceAccount(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "robot@example.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"token_uri":   "http://127.0.0.1:1/steal",
	})
	require.NoError(t, err)
	return string(raw)
}

func TestCredentials_ServiceAccount(t *testing.T) {
	f := newFakeDrive(t)
	claims := func() map[string]any {
		payload := strings.Split(f.grants[len(f.grants)-1].Get("assertion"), ".")[1]
		raw, err := base64.RawURLEncoding.DecodeString(payload)
		require.NoError(t, err)
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	account := map[string]any{"serviceAccountJson": serviceAccount(t), "subject": "ana@example.com", "folderId": "F", "name": "x", "fileId": "x"}

	// Signing in works although the key file points at another token address: it is not used.
	f.ok("list", account)
	assert.Equal(t, "ana@example.com", claims()["sub"])
	assert.Equal(t, "https://www.googleapis.com/auth/drive.readonly", claims()["scope"])

	f.ok("trash", account)
	assert.Equal(t, "https://www.googleapis.com/auth/drive", claims()["scope"])
}

func TestCredentials_Refuses(t *testing.T) {
	f := newFakeDrive(t)
	f.fails("list", map[string]any{"folderId": "F", "refreshToken": ""}, gdrive.ErrCredentialsRequired)

	out := f.run("list", map[string]any{"folderId": "F", "serviceAccountJson": "s3cret-not-json"})
	assert.Equal(t, gdrive.ErrBadServiceAccount.Error(), out.Data["error"])
	assert.Empty(t, f.grants)
}

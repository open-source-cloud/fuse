package http_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	fusehttp "github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStore() *files.Store {
	return files.New(objectstore.NewMemoryObjectStore())
}

func download(t *testing.T, store *files.Store, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range fusehttp.New(store).Functions {
		if f.ID == fusehttp.DownloadFunctionID {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatal("download function not found")
	return workflow.FunctionOutput{}
}

func TestDownload_SavesTheBodyUnderTheKey(t *testing.T) {
	body := "%PDF-1.7\x00\xff binary"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "agent/1", r.UserAgent())
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	store := newStore()

	out := download(t, store, map[string]any{
		"url": srv.URL + "/a.pdf", "file": "./in/a.pdf", "headers": map[string]any{"User-Agent": "agent/1"},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, map[string]any{"file": "in/a.pdf", "size": len(body), "contentType": "application/pdf", "status": 200,
		"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}, out.Data)
	saved, err := store.Get(context.Background(), "in/a.pdf")
	require.NoError(t, err)
	assert.Equal(t, body, string(saved))
}

func TestDownload_FailsWithoutSaving(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.NotFound(w, r)
		case "/chunked":
			_, _ = w.Write([]byte(strings.Repeat("x", 8)))
			w.(http.Flusher).Flush() // no Content-Length, so only reading tells the size
			_, _ = w.Write([]byte(strings.Repeat("x", 8)))
		default:
			_, _ = w.Write([]byte(strings.Repeat("x", 16)))
		}
	}))
	defer srv.Close()

	tests := []struct {
		name    string
		input   map[string]any
		wantErr string
	}{
		{name: "error status", input: map[string]any{"url": srv.URL + "/missing"}, wantErr: "404"},
		{name: "too large by Content-Length", input: map[string]any{"url": srv.URL + "/big", "maxBytes": 15}, wantErr: "too large"},
		{name: "too large while reading", input: map[string]any{"url": srv.URL + "/chunked", "maxBytes": 15}, wantErr: "too large"},
		{name: "other scheme", input: map[string]any{"url": "file:///etc/passwd"}, wantErr: "http or https"},
		{name: "relative url", input: map[string]any{"url": "/a.pdf"}, wantErr: "http or https"},
		{name: "key outside the files", input: map[string]any{"url": srv.URL, "file": "../a.pdf"}, wantErr: "invalid file key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newStore()
			if tt.input["file"] == nil {
				tt.input["file"] = "a.pdf"
			}

			out := download(t, store, tt.input)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.wantErr)
			exists, err := store.Exists(context.Background(), "a.pdf")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}

func TestDownload_FileOfExactlyTheLimitIsSaved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 16)))
	}))
	defer srv.Close()

	out := download(t, newStore(), map[string]any{"url": srv.URL, "file": "a", "maxBytes": 16})

	assert.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
}

func TestDownload_RedirectToAnotherHostDropsKeys(t *testing.T) {
	var got http.Header
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/file", http.StatusFound)
	}))
	defer srv.Close()

	out := download(t, newStore(), map[string]any{
		"url": srv.URL, "file": "a", "headers": map[string]any{"X-Api-Key": "secret", "User-Agent": "agent/1"},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Empty(t, got.Get("X-Api-Key"))
	assert.Equal(t, "agent/1", got.Get("User-Agent"))
}

func TestDownload_ErrorHidesTheURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	target := srv.URL + "/a?signature=secret"
	srv.Close()

	out := download(t, newStore(), map[string]any{"url": target, "file": "a"})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.NotContains(t, out.Data["error"], "secret")
}

func TestDownload_LimitIsTheOneOfTheStore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 16)))
	}))
	defer srv.Close()
	for name, tt := range map[string]struct {
		limit int64
		want  workflow.FunctionOutputStatus
	}{
		"fits":      {limit: 16, want: workflow.FunctionSuccess},
		"too large": {limit: 15, want: workflow.FunctionError},
	} {
		t.Run(name, func(t *testing.T) {
			out := download(t, newStore().WithMaxSize(tt.limit), map[string]any{"url": srv.URL, "file": "a", "maxBytes": 1 << 30})

			assert.Equal(t, tt.want, out.Status, "%v", out.Data)
		})
	}
}

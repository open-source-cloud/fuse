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
		{name: "no file and no text", input: map[string]any{"url": srv.URL, "file": ""}, wantErr: "set file"},
		{name: "file and text", input: map[string]any{"url": srv.URL, "asText": true}, wantErr: "not both"},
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
			out := download(t, newStore().WithMaxStreamSize(tt.limit), map[string]any{"url": srv.URL, "file": "a", "maxBytes": 1 << 30})

			assert.Equal(t, tt.want, out.Status, "%v", out.Data)
		})
	}
}

func TestDownload_LargerThanTheNodesThatHoldAFileNeedsMaxBytes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 16)))
	}))
	defer srv.Close()
	store := newStore().WithMaxSize(8)

	byDefault := download(t, store, map[string]any{"url": srv.URL, "file": "a"})
	asked := download(t, store, map[string]any{"url": srv.URL, "file": "a", "maxBytes": 16})

	assert.Contains(t, byDefault.Data["error"], files.ErrTooLarge.Error())
	assert.Equal(t, workflow.FunctionSuccess, asked.Status, "%v", asked.Data)
	assert.Equal(t, 16, asked.Data["size"])
}

func TestDownload_BodyCutShortLeavesNoFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("only this"))
	}))
	defer srv.Close()
	store := newStore()

	out := download(t, store, map[string]any{"url": srv.URL, "file": "a"})

	assert.Equal(t, workflow.FunctionError, out.Status)
	exists, err := store.Exists(context.Background(), "a")
	require.NoError(t, err)
	assert.False(t, exists)
}

type countingStore struct {
	objectstore.ObjectStore
	puts int
}

func (c *countingStore) Put(ctx context.Context, key string, data []byte) error {
	c.puts++
	return c.ObjectStore.Put(ctx, key, data)
}

func TestDownload_AsTextReturnsThePageAndSavesNothing(t *testing.T) {
	for name, tt := range map[string]struct{ contentType, body string }{
		"UTF-8":                        {contentType: "text/html", body: "<p>Edição</p>"},
		"charset of the header":        {contentType: "text/html; charset=iso-8859-1", body: "<p>Edi\xe7\xe3o</p>"},
		"other charset, not in header": {contentType: "text/html", body: "<p>Edi\xe7\xe3o</p>"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			objects := &countingStore{ObjectStore: objectstore.NewMemoryObjectStore()}

			out := download(t, files.New(objects), map[string]any{"url": srv.URL + "/list", "asText": true})

			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			assert.Equal(t, "<p>Edição</p>", out.Data["text"])
			assert.NotContains(t, out.Data, "file")
			assert.Zero(t, objects.puts)
		})
	}
}

func TestDownload_AsTextRefusesWhatDoesNotFitTheOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/binary" {
			_, _ = w.Write([]byte("PK\x03\x04\x00\x00"))
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20+1)))
	}))
	defer srv.Close()

	big := download(t, newStore(), map[string]any{"url": srv.URL + "/big", "asText": true})
	allowed := download(t, newStore(), map[string]any{"url": srv.URL + "/big", "asText": true, "maxBytes": 2 << 20})
	binary := download(t, newStore(), map[string]any{"url": srv.URL + "/binary", "asText": true})

	assert.Contains(t, big.Data["error"], "too large")
	assert.Equal(t, workflow.FunctionSuccess, allowed.Status, "%v", allowed.Data)
	assert.Contains(t, binary.Data["error"], "not text")
}

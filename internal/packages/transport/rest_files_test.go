package transport

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type receivedPart struct{ field, filename, contentType, body string }

func newMultipartServer(t *testing.T) (*httptest.Server, *[]receivedPart) {
	t.Helper()
	parts := &[]receivedPart{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reader, err := r.MultipartReader()
		if !assert.NoError(t, err) {
			return
		}
		for {
			part, err := reader.NextPart()
			if err != nil {
				return
			}
			body, _ := io.ReadAll(part)
			*parts = append(*parts, receivedPart{part.FormName(), part.FileName(), part.Header.Get("Content-Type"), string(body)})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, parts
}

func newFiles(t *testing.T) *files.Store {
	t.Helper()
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err := store.Put(t.Context(), "invoices/12.pdf", []byte("%PDF-1"))
	require.NoError(t, err)
	return store
}

func TestREST_MultipartBody(t *testing.T) {
	srv, parts := newMultipartServer(t)
	op := &workflow.HTTPOperation{BaseURL: srv.URL, Method: "POST", Path: "/uploads", Body: &workflow.HTTPRequestBody{
		ContentType: "multipart/form-data",
		Fields: []workflow.HTTPBodyField{
			{Input: "title", Name: "title"}, {Input: "tags", Name: "tags"}, {Input: "meta", Name: "meta"},
			{Input: "unset", Name: "unset"}, {Input: "main", Name: "main", File: true}, {Input: "others", Name: "others", File: true},
		},
	}}

	result, err := NewRESTFunctionTransport(op, newFiles(t)).ExecuteSync(restExecInfo(t, map[string]any{
		"title": "December",
		"tags":  []any{"a", 2},
		"meta":  map[string]any{"key": secrets.NewSecretValue("s3cret")},
		"main":  "invoices/12.pdf",
		"others": []any{
			map[string]any{"content": "a,b", "filename": "rows \"1\".csv", "contentType": "text/csv"},
			map[string]any{"contentBase64": base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))},
		},
	}))

	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, []receivedPart{
		{"title", "", "", "December"},
		{"tags", "", "", "a"},
		{"tags", "", "", "2"},
		{"meta", "", "application/json", `{"key":"s3cret"}`},
		{"main", "12.pdf", "application/pdf", "%PDF-1"},
		{"others", "rows \"1\".csv", "text/csv", "a,b"},
		{"others", "file", "image/png", "\x89PNG\r\n\x1a\n"},
	}, *parts)
}

func TestREST_FileBody(t *testing.T) {
	for contentType, want := range map[string]string{"application/octet-stream": "application/octet-stream", "*/*": "application/pdf"} {
		srv, got := newCapturingServer(t, http.StatusOK, `{}`)
		op := &workflow.HTTPOperation{BaseURL: srv.URL, Method: "PUT", Path: "/file",
			Body: &workflow.HTTPRequestBody{ContentType: contentType, Input: "body", File: true}}

		_, err := NewRESTFunctionTransport(op, newFiles(t)).ExecuteSync(restExecInfo(t, map[string]any{"body": "invoices/12.pdf"}))

		require.NoError(t, err)
		assert.Equal(t, "%PDF-1", got.body)
		assert.Equal(t, want, got.header.Get("Content-Type"))
	}
}

func TestREST_FileErrors(t *testing.T) {
	op := &workflow.HTTPOperation{BaseURL: "http://127.0.0.1:1", Method: "POST", Path: "/", Body: &workflow.HTTPRequestBody{
		ContentType: "multipart/form-data", Fields: []workflow.HTTPBodyField{{Input: "f", Name: "f", File: true}},
	}}
	for name, tt := range map[string]struct {
		value any
		want  string
	}{
		"missing key":      {"none.pdf", "file not found"},
		"outside of files": {"../workflows/x", "invalid file key"},
		"no source":        {map[string]any{"filename": "x"}, "no file given"},
		"not a file":       {7, "must be a file key"},
	} {
		t.Run(name, func(t *testing.T) {
			result, _ := NewRESTFunctionTransport(op, newFiles(t)).ExecuteSync(restExecInfo(t, map[string]any{"f": tt.value}))
			assert.Equal(t, workflow.FunctionError, result.Output.Status)
			assert.Contains(t, result.Output.Data["error"], tt.want)
		})
	}
}

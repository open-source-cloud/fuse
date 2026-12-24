package objectstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsHTML(t *testing.T) {
	tests := []struct {
		name string
		key  string
		data string
		want bool
	}{
		{name: "html name", key: "files/a/list.html", data: "x", want: true},
		{name: "htm name in capitals", key: "files/a/LIST.HTM", data: "x", want: true},
		{name: "page saved as a pdf", key: "files/a.pdf", data: "\n <!DOCTYPE html><html></html>", want: true},
		{name: "page after a byte order mark", key: "files/a.txt", data: "\xef\xbb\xbf<html><body>x</body></html>", want: true},
		{name: "xhtml with an xml declaration", key: "files/a.xml", data: `<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml"/>`, want: true},
		{name: "json with html in a field", key: "workflows/1/output.json", data: `{"body":"<!DOCTYPE html><html></html>"}`},
		{name: "json string with html", key: "workflows/1/output.json", data: `"<html></html>"`},
		{name: "csv with an html column", key: "files/a.csv", data: "id,body\n1,<p>x</p>"},
		{name: "xml", key: "files/a.xml", data: `<?xml version="1.0"?><invoice/>`},
		{name: "pdf", key: "files/a.pdf", data: "%PDF-1.7"},
		{name: "html in a folder name", key: "files/a.html/1.csv", data: "a,b"},
		{name: "markdown that starts with a tag", key: "files/readme.md", data: "<p align=\"center\">Logo</p>\n\n# Title"},
		{name: "page saved as markdown", key: "files/readme.md", data: "<html><body>x</body></html>", want: true},
		{name: "empty", key: "files/a.csv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isHTML(tt.key, []byte(tt.data)))
		})
	}
}

func TestS3ObjectStorePutStream_HTML(t *testing.T) {
	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			uploads.Add(1)
			w.Header().Set("ETag", `"1"`)
		}
	}))
	t.Cleanup(server.Close)
	store, err := NewS3ObjectStore(t.Context(), S3Config{
		Endpoint: server.URL, Bucket: "bucket", Region: "us-east-1", AccessKey: "key", SecretKey: "secret", RejectHTML: true,
	})
	require.NoError(t, err)

	pageErr := store.PutStream(t.Context(), "files/report", strings.NewReader(strings.Repeat(" ", 2000)+"<html></html>"))

	require.ErrorIs(t, pageErr, ErrHTMLRefused)
	assert.Zero(t, uploads.Load(), "the page must never reach the bucket")
}

func TestS3ObjectStorePut_HTML(t *testing.T) {
	for _, reject := range []bool{true, false} {
		// Arrange
		var uploads atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				uploads.Add(1)
			}
		}))
		t.Cleanup(server.Close)
		ctx := context.Background()
		store, err := NewS3ObjectStore(ctx, S3Config{
			Endpoint: server.URL, Bucket: "bucket", Region: "us-east-1", AccessKey: "key", SecretKey: "secret", RejectHTML: reject,
		})
		require.NoError(t, err)

		// Act
		pageErr := store.Put(ctx, "files/page.html", []byte("<html></html>"))
		jsonErr := store.Put(ctx, "workflows/1/output.json", []byte(`{"body":"<html></html>"}`))

		// Assert
		require.NoError(t, jsonErr)
		if reject {
			require.ErrorIs(t, pageErr, ErrHTMLRefused)
			assert.EqualValues(t, 1, uploads.Load(), "the page must never reach the bucket")
		} else {
			require.NoError(t, pageErr)
			assert.EqualValues(t, 2, uploads.Load())
		}
	}
}

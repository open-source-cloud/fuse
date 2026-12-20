package azure_test

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const account = "devstoreaccount1"

var accountKey = base64.StdEncoding.EncodeToString([]byte("not-a-real-key-not-a-real-key-32"))

// fakeBlob serves the three Blob REST calls the package makes: Put Blob, Get Blob and List Blobs.
type fakeBlob struct {
	mu    sync.Mutex
	blobs map[string][]byte
	types map[string]string
}

func (f *fakeBlob) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"+account+"/"), "/", 2)
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("comp") == "list":
		f.list(w, parts[0], r.URL.Query().Get("prefix"))
	case r.Method == http.MethodPut && len(parts) == 2:
		body, _ := io.ReadAll(r.Body)
		f.blobs[parts[0]+"/"+parts[1]] = body
		f.types[parts[0]+"/"+parts[1]] = r.Header.Get("x-ms-blob-content-type")
		w.Header().Set("ETag", `"0x1"`)
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodGet && len(parts) == 2:
		data, ok := f.blobs[parts[0]+"/"+parts[1]]
		if !ok {
			w.Header().Set("x-ms-error-code", "BlobNotFound")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", f.types[parts[0]+"/"+parts[1]])
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Header().Set("x-ms-blob-type", "BlockBlob")
		w.Header().Set("ETag", `"0x1"`)
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *fakeBlob) list(w http.ResponseWriter, container, prefix string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ContainerName="` + container + `"><Blobs>`)
	for k, v := range f.blobs {
		name := strings.TrimPrefix(k, container+"/")
		if !strings.HasPrefix(k, container+"/") || !strings.HasPrefix(name, prefix) {
			continue
		}
		fmt.Fprintf(&b, `<Blob><Name>%s</Name><Properties><Last-Modified>Fri, 18 Dec 2026 10:00:00 GMT</Last-Modified><Etag>0x1</Etag><Content-Length>%d</Content-Length><Content-Type>%s</Content-Type><BlobType>BlockBlob</BlobType></Properties></Blob>`, name, len(v), f.types[k])
	}
	b.WriteString(`</Blobs><NextMarker/></EnumerationResults>`)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(b.String()))
}

func connectionString(endpoint string) string {
	return fmt.Sprintf("DefaultEndpointsProtocol=http;AccountName=%s;AccountKey=%s;BlobEndpoint=%s/%s;", account, accountKey, endpoint, account)
}

func TestBlob_PutGetListAgainstFake(t *testing.T) {
	fake := &fakeBlob{blobs: map[string][]byte{}, types: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cs := connectionString(srv.URL)
	pkg := azure.New(cloudtest.NewStore(), cloud.Options{})

	put := cloudtest.Run(t, pkg, azure.BlobPutFunctionID, map[string]any{
		"container": "docs", "key": "contracts/c1.txt", "content": "assinado", "contentType": "text/plain", "connectionString": cs,
	})
	require.Equal(t, workflow.FunctionSuccess, put.Status, put.Data)
	assert.Equal(t, "text/plain", fake.types["docs/contracts/c1.txt"])

	get := cloudtest.Run(t, pkg, azure.BlobGetFunctionID, map[string]any{"container": "docs", "key": "contracts/c1.txt", "connectionString": cs})
	require.Equal(t, workflow.FunctionSuccess, get.Status, get.Data)
	assert.Equal(t, "assinado", get.Data["content"])

	list := cloudtest.Run(t, pkg, azure.BlobListFunctionID, map[string]any{"container": "docs", "prefix": "contracts/", "connectionString": cs})
	require.Equal(t, workflow.FunctionSuccess, list.Status, list.Data)
	require.Equal(t, 1, list.Data["count"])
	obj := list.Data["objects"].([]any)[0].(map[string]any)
	assert.Equal(t, "contracts/c1.txt", obj["key"])
	assert.EqualValues(t, 8, obj["size"])
	assert.Equal(t, "2026-12-18T10:00:00Z", obj["updated"])
}

func TestBlobSASURL_SignsWithAccountKey(t *testing.T) {
	out := cloudtest.Run(t, azure.New(nil, cloud.Options{}), azure.BlobSASURLFunctionID, map[string]any{
		"container": "docs", "key": "c1.pdf", "method": "PUT", "accountName": "acme", "accountKey": accountKey,
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	u, err := url.Parse(out.Data["url"].(string))
	require.NoError(t, err)
	assert.Equal(t, "acme.blob.core.windows.net", u.Host)
	assert.Equal(t, "/docs/c1.pdf", u.Path)
	assert.Equal(t, "cw", u.Query().Get("sp"))
	assert.NotEmpty(t, u.Query().Get("sig"))
}

func TestAzure_MissingAuthFails(t *testing.T) {
	pkg := azure.New(nil, cloud.Options{})

	blob := cloudtest.Run(t, pkg, azure.BlobGetFunctionID, map[string]any{"container": "docs", "key": "a"})
	sb := cloudtest.Run(t, pkg, azure.ServiceBusSendFunctionID, map[string]any{"queue": "orders", "body": "x"})

	assert.Equal(t, workflow.FunctionError, blob.Status)
	assert.Equal(t, workflow.FunctionError, sb.Status)
}

func TestServiceBusPublish_MapsMessage(t *testing.T) {
	f := &azure.FakeSender{}

	id, err := azure.PublishWithFake(t.Context(), f, "orders", []byte(`{"id":1}`), map[string]string{"tenant": "acme"}, "s-1")

	require.NoError(t, err)
	assert.Equal(t, "orders", f.Queue)
	require.NotNil(t, f.Sent)
	assert.Equal(t, id, *f.Sent.MessageID)
	assert.JSONEq(t, `{"id":1}`, string(f.Sent.Body))
	assert.Equal(t, "acme", f.Sent.ApplicationProperties["tenant"])
	assert.Equal(t, "s-1", *f.Sent.SessionID)
}

func TestAzure_DefaultCredentialNeedsServerOptIn(t *testing.T) {
	pkg := azure.New(nil, cloud.Options{})

	blob := cloudtest.Run(t, pkg, azure.BlobGetFunctionID, map[string]any{
		"container": "docs", "key": "a", "accountUrl": "https://acct.blob.core.windows.net/"})
	sb := cloudtest.Run(t, pkg, azure.ServiceBusSendFunctionID, map[string]any{
		"queue": "orders", "body": "x", "namespace": "ns.servicebus.windows.net"})

	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), blob.Data["error"])
	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), sb.Data["error"])
}

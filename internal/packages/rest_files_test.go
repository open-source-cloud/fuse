package packages_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestRegistry_RestFunctionsUploadFilesByKey(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = string(body)
	}))
	t.Cleanup(srv.Close)
	objects := objectstore.NewMemoryObjectStore()
	require.NoError(t, objects.Put(t.Context(), "files/a.txt", []byte("hello")))
	registry := packages.NewPackageRegistry()
	packages.NewInternalWithObjectStore(llm.NewRegistry(nil, ""), registry, nil, objects)

	registry.Register(workflow.NewPackage("acme/upload", workflow.NewFunction("put", workflow.FunctionMetadata{
		Transport: transport.REST,
		HTTP: &workflow.HTTPOperation{BaseURL: srv.URL, Method: "PUT", Path: "/",
			Body: &workflow.HTTPRequestBody{ContentType: "application/octet-stream", Input: "body", File: true}},
	}, nil)))
	pkg, err := registry.Get("acme/upload")
	require.NoError(t, err)
	input, err := workflow.NewFunctionInputWith(map[string]any{"body": "a.txt"})
	require.NoError(t, err)
	for _, fn := range pkg.Functions {
		result, err := fn.Transport.ExecuteSync(workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "default", input))
		require.NoError(t, err)
		assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	}
	assert.Equal(t, "hello", got)
}

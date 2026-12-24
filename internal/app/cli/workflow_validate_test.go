package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validateBase = `{"id":"s","name":"s","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"},{"id":"b","function":"FUNCTION"}],` +
	`"edges":[{"id":"e","from":"a","to":"b","input":[{"source":"schema","value":"abc","mapTo":"values"}]}]}`

func runValidate(t *testing.T, schema string, args ...string) (string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "flow.json")
	require.NoError(t, os.WriteFile(file, []byte(schema), 0o600))
	cmd := newWorkflowValidateCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append(args, file))
	err := cmd.Execute()
	return out.String(), err
}

func TestWorkflowValidateCommand_Offline(t *testing.T) {
	withFunction := func(id string) string {
		return string(bytes.ReplaceAll([]byte(validateBase), []byte("FUNCTION"), []byte(id)))
	}
	tests := []struct {
		name    string
		schema  string
		args    []string
		wantErr bool
		wantOut string
	}{
		{name: "error", schema: withFunction("no/such"), wantErr: true, wantOut: "error: nodes[1].function (b): "},
		{name: "warning", schema: withFunction("fuse/pkg/logic/sum"), wantOut: "warning: edges[0].input[0].value (e): "},
		{name: "strict warning", schema: withFunction("fuse/pkg/logic/sum"), args: []string{"--strict"}, wantErr: true, wantOut: "[input_type_mismatch]"},
		{name: "no problem", schema: `{"id":"s","name":"s","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[{"id":"e","from":"a","to":"a"}]}`, wantOut: "flow.json: ok"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runValidate(t, tt.schema, tt.args...)

			assert.Equal(t, tt.wantErr, err != nil, "%v", err)
			assert.Contains(t, out, tt.wantOut)
		})
	}
}

func TestWorkflowValidateCommand_Server(t *testing.T) {
	// Arrange
	t.Setenv(apiKeyEnv, "fuse_key")
	var path, authorization string
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"schemaId":"s","valid":false,"problems":[{"severity":"error","code":"unknown_function","path":"nodes[1].function","node":"b","message":"from the engine"}]}`))
	}))
	defer engine.Close()

	// Act
	out, err := runValidate(t, validateBase, "--server", engine.URL)
	assert.Error(t, err)
	assert.Contains(t, out, "error: nodes[1].function (b): from the engine")
	assert.Equal(t, "/v1/schemas/s/validate", path)
	assert.Equal(t, "Bearer fuse_key", authorization)

	// A file without an id never reaches the engine
	path = ""
	out, err = runValidate(t, `{"name":"s"}`, "--server", engine.URL)
	assert.Error(t, err)
	assert.Contains(t, out, "error: id: is required")
	assert.Empty(t, path)
}

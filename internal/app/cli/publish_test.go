package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSchemaEngine serves the schema routes from a real graph service in memory.
func newSchemaEngine(t *testing.T) (string, services.GraphService) {
	t.Helper()
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil).List() {
		registry.Register(pkg)
	}
	graphs := services.NewGraphService(repositories.NewMemoryGraphRepository(), registry)

	reply := func(w http.ResponseWriter, body any, err error) {
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			body = map[string]string{"message": err.Error()}
		}
		_ = json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/schemas", func(w http.ResponseWriter, _ *http.Request) {
		items, err := graphs.ListSchemas()
		var list dtos.SchemaListResponse
		for _, item := range items {
			list.Items = append(list.Items, dtos.GraphSchemaSummaryDTO{SchemaID: item.SchemaID, Name: item.Name})
		}
		reply(w, list, err)
	})
	mux.HandleFunc("GET /v1/schemas/{id}", func(w http.ResponseWriter, r *http.Request) {
		graph, err := graphs.FindByID(r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, graph.Schema(), nil)
	})
	mux.HandleFunc("POST /v1/schemas/{id}/validate", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		problems, err := graphs.ValidateSchema(r.PathValue("id"), raw)
		reply(w, map[string]any{"problems": problems}, err)
	})
	mux.HandleFunc("PUT /v1/schemas/{id}", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		schema, err := workflow.NewGraphSchemaFromJSON(raw)
		if err == nil {
			_, err = graphs.UpsertWithComment(r.PathValue("id"), schema, r.URL.Query().Get("comment"))
		}
		reply(w, map[string]string{"schemaId": r.PathValue("id")}, err)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL, graphs
}

func runPublish(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func writeWorkflow(t *testing.T, folder, file, content string) {
	t.Helper()
	path := filepath.Join(folder, file)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func flow(id, name string) string {
	return `{"name":"` + name + `","id":"` + id + `","tags":{},"nodes":[{"id":"a","function":"fuse/pkg/debug/nil"},{"id":"b","function":"fuse/pkg/debug/nil"}],` +
		`"edges":[{"id":"e","from":"a","to":"b"}]}`
}

func TestApply_PublishesOnlyWhatDiffers(t *testing.T) {
	// Arrange
	server, graphs := newSchemaEngine(t)
	folder := t.TempDir()
	writeWorkflow(t, folder, "one.json", flow("one", "One"))
	writeWorkflow(t, folder, "more/two.json", flow("two", "Two"))
	writeWorkflow(t, folder, ".hidden/three.json", `not a workflow`)
	writeWorkflow(t, folder, "README.md", `not a workflow`)
	other, err := workflow.NewGraphSchemaFromJSON([]byte(flow("other", "Other")))
	require.NoError(t, err)
	_, err = graphs.Upsert("other", other)
	require.NoError(t, err)

	// A diff saves nothing
	out, err := runPublish(t, newDiffCommand(), "--server", server, folder)
	require.NoError(t, err)
	assert.Contains(t, out, "new: one (")
	assert.Contains(t, out, "only on the engine, left as they are: other\n2 new, 0 changed, 0 unchanged\n")
	_, err = graphs.FindByID("one")
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)

	// The first apply saves both
	out, err = runPublish(t, newApplyCommand(), "--server", server, "--comment", "commit 1", folder)
	require.NoError(t, err)
	assert.Contains(t, out, "published: one\n")
	assert.Contains(t, out, "published: two\n")

	// The next one saves only the file that changed
	writeWorkflow(t, folder, "one.json", flow("one", "Uno"))
	out, err = runPublish(t, newApplyCommand(), "--server", server, "--comment", "commit 2", folder)
	require.NoError(t, err)
	assert.Contains(t, out, "-  \"name\": \"One\",\n+  \"name\": \"Uno\",\n")
	assert.Contains(t, out, "0 new, 1 changed, 1 unchanged\npublished: one\n")
	assert.NotContains(t, out, "published: two")

	versions, err := graphs.ListVersions("one")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, "commit 1", versions[0].Comment)
	assert.Equal(t, "commit 2", versions[1].Comment)
	versions, err = graphs.ListVersions("two")
	require.NoError(t, err)
	assert.Len(t, versions, 1)
	_, err = graphs.FindByID("other")
	assert.NoError(t, err, "a workflow without a file stays")
}

func TestApply_PublishesNothingWhenAFileFails(t *testing.T) {
	warning := `{"id":"bad","name":"Bad","unknown":1,"nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[{"id":"e","from":"a","to":"a"}]}`
	tests := []struct {
		name    string
		file    string
		args    []string
		wantErr string
	}{
		{name: "error", file: `{"id":"bad","name":"Bad","nodes":[{"id":"a","function":"no/such"}],"edges":[{"id":"e","from":"a","to":"a"}]}`, wantErr: "1 of 2 workflow files failed"},
		{name: "not JSON", file: `{`, wantErr: "1 of 2 workflow files failed"},
		{name: "no id", file: `{"name":"Bad"}`, wantErr: "1 of 2 workflow files failed"},
		{name: "strict warning", file: warning, args: []string{"--strict"}, wantErr: "1 of 2 workflow files failed"},
		{name: "same id twice", file: flow("good", "Again"), wantErr: `both have the workflow id "good"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, graphs := newSchemaEngine(t)
			folder := t.TempDir()
			writeWorkflow(t, folder, "a.json", flow("good", "Good"))
			writeWorkflow(t, folder, "b.json", tt.file)

			_, err := runPublish(t, newApplyCommand(), append(tt.args, "--server", server, folder)...)

			assert.ErrorContains(t, err, tt.wantErr)
			saved, err := graphs.ListSchemas()
			require.NoError(t, err)
			assert.Empty(t, saved)
		})
	}

	t.Run("empty folder", func(t *testing.T) {
		server, _ := newSchemaEngine(t)
		_, err := runPublish(t, newApplyCommand(), "--server", server, t.TempDir())
		assert.ErrorContains(t, err, "no .json files")
	})
}

func TestApply_KnowsTheSubWorkflowsOfTheFolder(t *testing.T) {
	server, _ := newSchemaEngine(t)
	folder := t.TempDir()
	parent := func(child string) string {
		return `{"id":"parent","name":"Parent","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"},{"id":"b","function":"system/subworkflow"}],` +
			`"edges":[{"id":"e","from":"a","to":"b","input":[{"source":"schema","value":"` + child + `","mapTo":"schemaId"}]}]}`
	}
	writeWorkflow(t, folder, "child.json", flow("child", "Child"))

	writeWorkflow(t, folder, "parent.json", parent("missing"))
	out, err := runPublish(t, newDiffCommand(), "--server", server, "--strict", folder)
	assert.Error(t, err)
	assert.Contains(t, out, "[unknown_schema]")

	writeWorkflow(t, folder, "parent.json", parent("child"))
	out, err = runPublish(t, newDiffCommand(), "--server", server, "--strict", folder)
	assert.NoError(t, err)
	assert.NotContains(t, out, "[unknown_schema]")
}

// A workflow that was just saved must not show as changed, whatever fields it uses.
func TestDiff_SavedExamplesAreUnchanged(t *testing.T) {
	server, graphs := newSchemaEngine(t)
	examples, err := filepath.Glob("../../../examples/workflows/*.json")
	require.NoError(t, err)
	require.NotEmpty(t, examples)
	p, err := newPublisher(newDiffCommand(), publishFlags{server: server})
	require.NoError(t, err)

	for _, path := range examples {
		raw, err := os.ReadFile(path) //nolint:gosec // files of the repository
		require.NoError(t, err)
		schema, err := workflow.NewGraphSchemaFromJSON(raw)
		require.NoError(t, err)
		if _, err := graphs.Upsert(schema.ID, schema); err != nil {
			t.Logf("%s needs an external package: %v", path, err)
			continue
		}

		diff, err := p.diff(t.Context(), workflowFile{path: path, id: schema.ID, raw: raw})

		require.NoError(t, err)
		assert.Empty(t, diff, path)
	}
}

func TestDiff_RefusesAFieldOnlyTheEngineKnows(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"problems":[],"items":[]}`)) // a newer engine finds no problem
	}))
	defer engine.Close()
	folder := t.TempDir()
	writeWorkflow(t, folder, "a.json", `{"id":"a","name":"A","fromTheFuture":1,"nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[{"id":"e","from":"a","to":"a"}]}`)

	_, err := runPublish(t, newDiffCommand(), "--server", engine.URL, folder)

	assert.ErrorContains(t, err, "does not know the field fromTheFuture")
}

func TestApply_TelegramBotNotUpdated(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"problems":[],"items":[],"schemaId":"a","telegramWebhook":{"action":"failed","error":"no token"}}`))
	}))
	defer engine.Close()
	folder := t.TempDir()
	writeWorkflow(t, folder, "a.json", flow("a", "A"))

	out, err := runPublish(t, newApplyCommand(), "--server", engine.URL, folder)

	assert.Contains(t, out, "published: a")
	assert.ErrorContains(t, err, "a was published, but its Telegram bot was not updated: no token")
}

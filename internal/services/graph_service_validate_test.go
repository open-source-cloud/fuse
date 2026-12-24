package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newValidationService(t *testing.T) (GraphService, repositories.GraphRepository) {
	t.Helper()
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil).List() {
		registry.Register(pkg)
	}
	repo := repositories.NewMemoryGraphRepository()
	return NewGraphService(repo, registry, nil), repo
}

// A schema is valid exactly when a save accepts it, for the examples and for broken copies of one.
func TestGraphService_ValidateSchema_AgreesWithUpsert(t *testing.T) {
	const base = `{"id":"s","name":"s","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"},{"id":"b","function":"fuse/pkg/logic/sum"}],` +
		`"edges":[{"id":"e","from":"a","to":"b","input":[{"source":"schema","value":[1],"mapTo":"values"}]}]}`
	schemas := map[string]string{
		"base":             base,
		"no id is fine":    strings.Replace(base, `"id":"s",`, "", 1),
		"warning only":     strings.Replace(base, `[1]`, `"abc"`, 1),
		"unknown field":    strings.Replace(base, `"name":"s"`, `"name":"s","x":1`, 1),
		"field case":       strings.Replace(base, `"name"`, `"NAME"`, 1),
		"no name":          strings.Replace(base, `"name":"s",`, "", 1),
		"long name":        strings.Replace(base, `"name":"s"`, `"name":"`+strings.Repeat("n", 101)+`"`, 1),
		"name as number":   strings.Replace(base, `"name":"s"`, `"name":1`, 1),
		"no edges":         `{"id":"s","name":"s","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[]}`,
		"no nodes":         `{"id":"s","name":"s","nodes":[],"edges":[]}`,
		"unknown function": strings.Replace(base, "logic/sum", "logic/nope", 1),
		"unknown package":  strings.Replace(base, "fuse/pkg/logic", "other", 1),
		"unknown node":     strings.Replace(base, `"to":"b"`, `"to":"c"`, 1),
		"bad duration":     strings.Replace(base, `"name":"s"`, `"name":"s","timeout":{"total":"soon"}`, 1),
		"duration number":  strings.Replace(base, `"name":"s"`, `"name":"s","timeout":{"total":1000}`, 1),
		"bad trigger type": strings.Replace(base, `"name":"s"`, `"name":"s","triggerConfig":{"type":"timer"}`, 1),
		"not json":         `{`,
	}
	dir := filepath.Join("..", "..", "examples", "workflows")
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // G304: files of this repository
		require.NoError(t, err)
		schemas[filepath.Base(file)] = string(raw)
	}

	for name, raw := range schemas {
		t.Run(name, func(t *testing.T) {
			// Arrange
			service, repo := newValidationService(t)

			// Act
			problems, err := service.ValidateSchema("s", []byte(raw))

			// Assert
			require.NoError(t, err)
			saved, err := repo.List()
			require.NoError(t, err)
			assert.Empty(t, saved, "a check must not save the schema")

			schema, err := workflow.NewGraphSchemaFromJSON([]byte(raw))
			if err == nil {
				_, err = service.Upsert("s", schema)
			}
			assert.Equal(t, err == nil, !workflow.HasSchemaErrors(problems), "save: %v, check: %+v", err, problems)
		})
	}
}

// The examples are what people copy, so they have no warnings. The two mermaid ones only show a
// drawing, and the browser one needs a worker's package.
func TestGraphService_ValidateSchema_ExamplesHaveNoWarnings(t *testing.T) {
	skip := map[string]bool{"mermaid-test.json": true, "mermaid-loop-test.json": true, "browser-scrape-example.json": true}
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "workflows", "*.json"))
	require.NoError(t, err)
	for _, file := range files {
		if skip[filepath.Base(file)] {
			continue
		}
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file) //nolint:gosec // G304: files of this repository
			require.NoError(t, err)
			service, _ := newValidationService(t)

			problems, err := service.ValidateSchema("", raw)

			require.NoError(t, err)
			for _, p := range problems {
				assert.Equal(t, workflow.ProblemUnknownSchema, p.Code, "%+v", p) // its child is another example
			}
		})
	}
}

package repotest

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// Runs checks the lists of executions (ADR-0098). saveGraph stores a schema.
func Runs(t *testing.T, workflows repositories.WorkflowRepository, traces repositories.TraceRepository, saveGraph func(*testing.T, *workflow.Graph)) {
	t.Helper()
	graph, err := workflow.NewGraph(&workflow.GraphSchema{
		ID: "listed", Name: "Listed",
		Nodes:       []*workflow.NodeSchema{{ID: "a", Function: "debug/nil"}, {ID: "b", Function: "debug/nil"}},
		Edges:       []*workflow.EdgeSchema{{ID: "e", From: "a", To: "b"}},
		RunMetadata: map[string]string{"product": "billing", "client": "{{input.client}}"},
	})
	require.NoError(t, err)
	saveGraph(t, graph)

	create := func(environment, client, failure string) string {
		wf := workflow.New(pkgwf.NewID(), graph, environment)
		wf.Accept(map[string]any{"client": client})
		require.NoError(t, workflows.Create(wf))
		if failure == "" {
			return wf.ID().String()
		}
		wf.Fail(failure)
		require.NoError(t, traces.Save(workflow.BuildTrace(wf.ID().String(), "listed", wf.Journal().Entries())))
		require.NoError(t, workflows.Save(wf))
		return wf.ID().String()
	}
	long := "Card REFUSED " + strings.Repeat("é", 3000)
	acme := create("staging", "acme", "")
	acmeFailed := create("production", "acme", long)
	other := create("production", "o'neil 100%", "timeout")
	unnamed := create("production", "", "")
	require.NoError(t, workflows.SaveSubWorkflowRef(&workflow.SubWorkflowRef{
		ParentWorkflowID: pkgwf.ID(acme), ParentExecID: "exec-1", ChildWorkflowID: pkgwf.ID(other), ChildSchemaID: "listed",
	}))

	tests := map[string]struct {
		filter repositories.ExecutionListFilter
		want   []string
	}{
		"all":                    {want: []string{unnamed, other, acmeFailed, acme}},
		"one execution":          {filter: repositories.ExecutionListFilter{WorkflowID: other}, want: []string{other}},
		"started by another":     {filter: repositories.ExecutionListFilter{ParentID: acme}, want: []string{other}},
		"started nothing":        {filter: repositories.ExecutionListFilter{ParentID: other}},
		"environment":            {filter: repositories.ExecutionListFilter{Environment: "staging"}, want: []string{acme}},
		"one value":              {filter: repositories.ExecutionListFilter{Metadata: map[string]string{"client": "acme"}}, want: []string{acmeFailed, acme}},
		"two values":             {filter: repositories.ExecutionListFilter{Metadata: map[string]string{"client": "o'neil 100%", "product": "billing"}}, want: []string{other}},
		"values must all match":  {filter: repositories.ExecutionListFilter{Metadata: map[string]string{"client": "acme", "product": "mail"}}},
		"part of a value":        {filter: repositories.ExecutionListFilter{Metadata: map[string]string{"client": "acm"}}},
		"unknown name":           {filter: repositories.ExecutionListFilter{Metadata: map[string]string{"region": ""}}},
		"error in another case":  {filter: repositories.ExecutionListFilter{Error: "card refused"}, want: []string{acmeFailed}},
		"wildcards are not used": {filter: repositories.ExecutionListFilter{Error: "%"}},
		"every filter": {
			filter: repositories.ExecutionListFilter{
				SchemaID: "listed", Status: "error", Environment: "production", Error: "refused",
				From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Metadata: map[string]string{"client": "acme"},
			},
			want: []string{acmeFailed},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.filter.SchemaID = "listed"

			page, err := workflows.FindExecutions(tt.filter)

			require.NoError(t, err)
			ids := []string{}
			for _, item := range page.Items {
				ids = append(ids, item.WorkflowID)
			}
			assert.ElementsMatch(t, tt.want, ids)
			assert.Equal(t, len(tt.want), page.Total)
		})
	}

	t.Run("what a row has", func(t *testing.T) {
		page, err := workflows.FindExecutions(repositories.ExecutionListFilter{Error: "refused"})

		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		item := page.Items[0]
		assert.Equal(t, "production", item.Environment)
		assert.Equal(t, map[string]string{"product": "billing", "client": "acme"}, item.Metadata)
		assert.Equal(t, string([]rune(long)[:repositories.MaxListedError]), item.Error)
	})

	t.Run("metadata of one execution", func(t *testing.T) {
		got, err := workflows.FindRunMetadata(unnamed)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"product": "billing"}, got)

		got, err = workflows.FindRunMetadata(pkgwf.NewID().String())
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// RunWith returns a function that stores a run with the given metadata and returns its id.
func RunWith(workflows repositories.WorkflowRepository, saveGraph func(*testing.T, *workflow.Graph)) func(*testing.T, map[string]string) string {
	return func(t *testing.T, metadata map[string]string) string {
		t.Helper()
		graph, err := workflow.NewGraph(&workflow.GraphSchema{
			ID: "with-metadata", Name: "With metadata", RunMetadata: metadata,
			Nodes: []*workflow.NodeSchema{{ID: "a", Function: "debug/nil"}, {ID: "b", Function: "debug/nil"}},
			Edges: []*workflow.EdgeSchema{{ID: "e", From: "a", To: "b"}},
		})
		require.NoError(t, err)
		saveGraph(t, graph)
		wf := workflow.New(pkgwf.NewID(), graph, "default")
		wf.Accept(nil)
		require.NoError(t, workflows.Create(wf))
		return wf.ID().String()
	}
}

//go:build e2e

package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests ask for more than an engine can give, by mistake or on purpose. The answer is an error,
// and the engine goes on: it would restart, or grow until the platform kills it, and take the work of
// everybody else with it.

func TestE2E_limits_requestsMadeToFillTheMemory_areRefused(t *testing.T) {
	hc, base := RequireE2E(t)
	for name, body := range map[string]string{
		"a very large body": `{"schemaID":"e2e-feature-limits","input":{"a":"` + strings.Repeat("x", 60<<20) + `"}}`,
		"a very deep body":  `{"schemaID":"e2e-feature-limits","input":{"a":` + strings.Repeat("[", 5<<20) + strings.Repeat("]", 5<<20) + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, _, err := POSTJSON(hc, base+"/v1/workflows/trigger", []byte(body))

			if err == nil { // the server may also close the connection before it read everything
				assert.GreaterOrEqual(t, status, http.StatusBadRequest)
				assert.Less(t, status, http.StatusInternalServerError)
			}
			if err == nil && len(body) > handlers.MaxTriggerBody {
				assert.Equal(t, http.StatusRequestEntityTooLarge, status)
			}
			require.NoError(t, WaitForHealth(hc, base))
		})
	}
}

func TestE2E_limits_workflowThatStartsItself_endsInError(t *testing.T) {
	hc, base := RequireE2E(t)
	c := featureClient(t)
	schema := chain("limits-itself", step{"again", "system/subworkflow", inputs{"schemaId": "e2e-feature-limits-itself"}})
	_, err := c.UpsertSchema(t.Context(), schema.ID, schema)
	require.NoError(t, err)

	started, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)

	// It waits for the run it started, and that one for the next, so it ends only when the row ends.
	final, err := WaitForWorkflowTerminal(hc, base, started.WorkflowID, LongStatusTimeout)
	require.NoError(t, err)
	assert.Equal(t, "error", final.Status)
}

func TestE2E_limits_expressionThatGrowsWithoutEnd_failsTheStep(t *testing.T) {
	hc, base := RequireE2E(t)
	c := featureClient(t)
	schema := chain("limits-expression", step{"grow", "fuse/pkg/data/map", inputs{
		"items": []any{1}, "expression": `map(1..100000, {map(1..100000, {repeat("x", 100000)})})`,
	}})
	_, err := c.UpsertSchema(t.Context(), schema.ID, schema)
	require.NoError(t, err)

	started, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)

	final, err := WaitForWorkflowTerminal(hc, base, started.WorkflowID, LongStatusTimeout)
	require.NoError(t, err)
	assert.Equal(t, "error", final.Status)
	require.NoError(t, WaitForHealth(hc, base))
}

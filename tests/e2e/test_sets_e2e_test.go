//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testRun struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Report struct {
		Passed int `json:"passed"`
		Failed int `json:"failed"`
	} `json:"report"`
}

func postTestRun(t *testing.T, hc *http.Client, url, body string) testRun {
	t.Helper()
	status, raw, err := POSTJSON(hc, url, []byte(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, status, string(raw))
	var run testRun
	require.NoError(t, json.Unmarshal(raw, &run))
	return run
}

func getJSON(t *testing.T, hc *http.Client, url string, into any) {
	t.Helper()
	status, raw, err := GET(hc, url)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, string(raw))
	require.NoError(t, json.Unmarshal(raw, into))
}

func TestTestSet_ScoresTwoRunsAndWritesNoExecution(t *testing.T) {
	hc, base := RequireE2E(t)
	schema := chain("test-set", step{"total", fnSum, inputs{"values": []any{1, 2}}})
	_, err := featureClient(t).UpsertSchema(context.Background(), schema.ID, schema)
	require.NoError(t, err)
	set := base + "/v1/test-sets/e2e"
	put := func(url, body string) {
		status, err := PUTJSON(hc, url, []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, status)
	}
	put(set, `{"schemaId":"`+schema.ID+`","step":"total","checks":[{"name":"sum","field":"sum","kind":"number"}]}`)
	put(set+"/examples", `{"examples":[
		{"id":"fixed","input":{},"expected":{"sum":3}},
		{"id":"given","input":{"values":[2,2]},"expected":{"sum":4}}]}`)

	ended := func(run testRun) testRun {
		require.Eventually(t, func() bool {
			getJSON(t, hc, base+"/v1/test-runs/"+run.ID, &run)
			return run.Status == finished
		}, timeout, StatusPollInterval)
		return run
	}
	today := ended(postTestRun(t, hc, set+"/runs", `{}`))
	change := ended(postTestRun(t, hc, set+"/runs", `{"overrides":[{"step":"total","input":"values","value":[4]}]}`))

	assert.Equal(t, 2, today.Report.Passed)
	assert.Equal(t, 1, change.Report.Failed)
	var comparison struct {
		Compared int      `json:"compared"`
		Broken   []string `json:"broken"`
	}
	getJSON(t, hc, base+"/v1/test-runs/"+today.ID+"/compare/"+change.ID, &comparison)
	assert.Equal(t, 2, comparison.Compared)
	assert.Equal(t, []string{"fixed"}, comparison.Broken)
	var traces struct {
		Total int `json:"total"`
	}
	getJSON(t, hc, base+"/v1/schemas/"+schema.ID+"/traces", &traces)
	assert.Zero(t, traces.Total)
}

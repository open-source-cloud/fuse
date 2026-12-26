//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestE2E_GET_health(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	url := base + "/health"

	// Act
	code, body, err := GET(client, url)

	// Assert
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	var resp struct {
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.Equal(t, "OK", resp.Message)
}

func TestE2E_GET_v1_packages(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	url := base + pathV1Packages

	// Act
	code, body, err := GET(client, url)

	// Assert
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	var resp struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Metadata struct {
			Total int `json:"total"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.GreaterOrEqual(t, resp.Metadata.Total, 0)
	assert.Len(t, resp.Items, resp.Metadata.Total)
}

func TestE2E_GET_v1_packages_byID(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange — pick first package from list
	listCode, listBody, err := GET(client, base+pathV1Packages)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listCode)
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(listBody, &list))
	require.NotEmpty(t, list.Items, "need at least one registered package")
	packageID := list.Items[0].ID
	url := fmt.Sprintf("%s%s/%s", base, pathV1Packages, packageID)

	// Act
	code, body, err := GET(client, url)

	// Assert
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	var pkg struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &pkg))
	assert.Equal(t, packageID, pkg.ID)
}

func TestE2E_PUT_GET_v1_schemas_roundTrip(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	dir := WorkflowsDirForTests(t)

	// Arrange
	schemaID := "smallest-test"
	file := filepath.Join(dir, schemaID+".json")
	payload, err := ReadSchemaFile(dir, file)
	require.NoError(t, err)
	putURL := fmt.Sprintf("%s/v1/schemas/%s", base, schemaID)

	// Act — upsert
	putCode, err := PUTJSON(client, putURL, payload)
	require.NoError(t, err)

	// Assert — PUT
	require.Equal(t, http.StatusOK, putCode)

	// Act — fetch
	getCode, getBody, err := GET(client, putURL)

	// Assert — GET
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, getCode)
	var schema struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(getBody, &schema))
	assert.Equal(t, schemaID, schema.ID)
}

func TestE2E_missingSchema_answers404(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	schemaID := "missing-" + uuid.NewString()

	// Act
	getCode, _, err := GET(client, base+"/v1/schemas/"+schemaID)
	require.NoError(t, err)
	reqBody, err := MarshalTriggerBody(schemaID)
	require.NoError(t, err)
	triggerCode, triggerBody, err := POSTJSON(client, base+"/v1/workflows/trigger", reqBody)
	require.NoError(t, err)

	// Assert
	assert.Equal(t, http.StatusNotFound, getCode)
	assert.Equal(t, http.StatusNotFound, triggerCode, string(triggerBody))
	assert.NotContains(t, string(triggerBody), "workflowId")
}

func TestE2E_GET_v1_schemas_list(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	code, body, err := GET(client, base+"/v1/schemas")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)

	var resp struct {
		Items []struct {
			SchemaID string `json:"schemaID"`
			Name     string `json:"name"`
		} `json:"items"`
		Metadata struct {
			Total int `json:"total"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.GreaterOrEqual(t, resp.Metadata.Total, 0)
	assert.Len(t, resp.Items, resp.Metadata.Total)
}

func TestE2E_PUT_v1_packages_roundTrip(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange: load a built-in package
	packageID := "fuse/pkg/logic"
	getURL := fmt.Sprintf("%s%s/%s", base, pathV1Packages, packageID)
	gc, pkgBody, err := GET(client, getURL)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, gc)

	// Built-in packages are reserved, so putting one back is rejected.
	builtinCode, err := PUTJSON(client, getURL, pkgBody)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, builtinCode)

	// The same data under a user namespace is accepted and readable.
	var pkg map[string]any
	require.NoError(t, json.Unmarshal(pkgBody, &pkg))
	userID := "e2e/" + uuid.New().String()
	pkg["id"] = userID
	userBody, err := json.Marshal(pkg)
	require.NoError(t, err)
	userURL := fmt.Sprintf("%s%s/%s", base, pathV1Packages, userID)

	// Act
	putCode, err := PUTJSON(client, userURL, userBody)

	// Assert
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, putCode)
	deletePackageAfter(t, sdkClient(t, client, base), userID)
	getCode, _, err := GET(client, userURL)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, getCode)
}

func TestE2E_concurrencyLimit_freesTheSlotOfAFinishedWorkflow(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	schemaID := "e2e-concurrency-" + uuid.New().String()
	schema := map[string]any{
		"id":          schemaID,
		"name":        "Concurrency limit",
		"concurrency": map[string]any{"limit": 1},
		"nodes": []map[string]any{
			{"id": "start", "function": "fuse/pkg/debug/nil"},
			{"id": "end", "function": "fuse/pkg/debug/nil"},
		},
		"edges": []map[string]any{{"id": "start-to-end", "from": "start", "to": "end"}},
	}
	payload, err := json.Marshal(schema)
	require.NoError(t, err)
	code, err := PUTJSON(client, base+"/v1/schemas/"+schemaID, payload)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)

	// Act + Assert: more runs than slots, one after the other
	for range 3 {
		wfID := TriggerExampleWorkflow(t, client, base, schemaID)
		resp, err := WaitForWorkflowTerminal(client, base, wfID, DefaultStatusTimeout)
		require.NoError(t, err, "a finished run must free its slot for the next one")
		assert.Equal(t, "finished", resp.Status)
	}
}

func TestE2E_concurrencyKey_limitsEachValue(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	schemaID := "e2e-concurrency-key-" + uuid.New().String()
	schema := map[string]any{
		"id":          schemaID,
		"name":        "Concurrency key",
		"concurrency": map[string]any{"limit": 1, "key": "input.customerId"},
		"nodes": []map[string]any{
			{"id": "start", "function": "fuse/pkg/debug/nil"},
			{"id": "wait", "function": "system/wait"},
		},
		"edges": []map[string]any{{"id": "start-to-wait", "from": "start", "to": "wait"}},
	}
	payload, err := json.Marshal(schema)
	require.NoError(t, err)
	code, err := PUTJSON(client, base+"/v1/schemas/"+schemaID, payload)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	trigger := func(customer string) string {
		body, marshalErr := json.Marshal(map[string]any{"schemaID": schemaID, "input": map[string]any{"customerId": customer}})
		require.NoError(t, marshalErr)
		triggerCode, respBody, postErr := POSTJSON(client, base+"/v1/workflows/trigger", body)
		require.NoError(t, postErr)
		require.Equal(t, http.StatusOK, triggerCode, "body=%s", string(respBody))
		var resp struct {
			WorkflowID string `json:"workflowId"`
		}
		require.NoError(t, json.Unmarshal(respBody, &resp))
		return resp.WorkflowID
	}
	cancel := func(wfID string) {
		cancelCode, respBody, cancelErr := POSTJSON(client, base+"/v1/workflows/"+wfID+"/cancel", []byte(`{"reason":"e2e"}`))
		require.NoError(t, cancelErr)
		require.Equal(t, http.StatusOK, cancelCode, "body=%s", string(respBody))
	}

	// Act: the first customer fills its limit and has a second run waiting
	firstA := trigger("a")
	_, err = WaitForWorkflowStatus(client, base, firstA, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)
	secondA := trigger("a")
	onlyB := trigger("b")

	// Assert
	_, err = WaitForWorkflowStatus(client, base, onlyB, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err, "another customer has its own limit")
	_, err = WaitForWorkflowStatus(client, base, secondA, "untriggered", DefaultStatusTimeout)
	require.NoError(t, err, "the same customer waits for its slot")
	cancelled := trigger("a")
	_, err = WaitForWorkflowStatus(client, base, cancelled, "untriggered", DefaultStatusTimeout)
	require.NoError(t, err)
	cancel(cancelled)
	_, err = WaitForWorkflowStatus(client, base, cancelled, "cancelled", DefaultStatusTimeout)
	require.NoError(t, err, "a waiting run can be cancelled")

	// A cancel can come while the run is just entering the queue.
	atOnce := make([]string, 60)
	for i := range atOnce {
		atOnce[i] = trigger("a")
		cancel(atOnce[i])
	}
	for _, id := range atOnce {
		_, err = WaitForWorkflowStatus(client, base, id, "cancelled", DefaultStatusTimeout)
		require.NoError(t, err, "a run cancelled right after its trigger")
	}

	cancel(firstA)
	_, err = WaitForWorkflowStatus(client, base, secondA, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err, "a free slot goes to the run that waits")
	cancel(secondA)
	cancel(onlyB)
}

func TestE2E_POST_v1_workflows_cancel_tellsWhenThereIsNothingToCancel(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)
	UpsertSchema(t, client, base, WorkflowsDirForTests(t), "smallest-test")
	finishedID, _ := TriggerAndWaitTerminal(t, client, base, "smallest-test", DefaultStatusTimeout)

	for name, tt := range map[string]struct {
		workflowID string
		wantCode   int
	}{
		"unknown workflow": {uuid.New().String(), http.StatusNotFound},
		"ended workflow":   {finishedID, http.StatusConflict},
	} {
		code, body, err := POSTJSON(client, fmt.Sprintf("%s/v1/workflows/%s/cancel", base, tt.workflowID), []byte(`{"reason":"e2e"}`))

		require.NoError(t, err, name)
		assert.Equal(t, tt.wantCode, code, "%s: body=%s", name, string(body))
	}
}

func TestE2E_cancelSleepingWorkflow_staysCancelled(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	wfID := UpsertAndTriggerExampleWorkflow(t, client, base, WorkflowsDirForTests(t), "awakeable-test")
	_, err := WaitForWorkflowStatus(client, base, wfID, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)

	// Act
	code, body, err := POSTJSON(client, fmt.Sprintf("%s/v1/workflows/%s/cancel", base, wfID), []byte(`{"reason":"e2e"}`))

	// Assert
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "body=%s", string(body))
	resp, err := WaitForWorkflowTerminal(client, base, wfID, DefaultStatusTimeout)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", resp.Status)
}

func TestE2E_POST_v1_workflows_execs_asyncResult(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange — valid body; workflow handler may not exist → 500 is acceptable for smoke
	wfID := uuid.New().String()
	execID := "e2e-exec-" + uuid.New().String()[:8]
	url := fmt.Sprintf("%s/v1/workflows/%s/execs/%s", base, wfID, execID)
	body := []byte(`{"result":{"status":"success","data":{"ok":true}}}`)

	// Act
	code, respBody, err := POSTJSON(client, url, body)

	// Assert — endpoint accepts JSON; delivery may fail if no running workflow actor
	require.NoError(t, err)
	assert.Contains(t, []int{http.StatusOK, http.StatusInternalServerError}, code,
		"async result endpoint should respond; body=%s", string(respBody))
	if code == http.StatusOK {
		var resp struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal(respBody, &resp))
		assert.Equal(t, "OK", resp.Code)
	}
}

func TestE2E_listAndResolveAwakeable_finishesWorkflow(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	wfID := UpsertAndTriggerExampleWorkflow(t, client, base, WorkflowsDirForTests(t), "awakeable-test")
	_, err := WaitForWorkflowStatus(client, base, wfID, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)

	// Act
	awakeableID, err := PendingAwakeableID(client, base, wfID)
	require.NoError(t, err)
	url := fmt.Sprintf("%s/v1/awakeables/%s/resolve", base, awakeableID)
	code, body, err := POSTJSON(client, url, []byte(`{"data":{"approved":true}}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "body=%s", string(body))

	// Assert
	resp, err := WaitForWorkflowTerminal(client, base, wfID, DefaultStatusTimeout)
	require.NoError(t, err)
	assert.Equal(t, "finished", resp.Status)
	code, _, err = POSTJSON(client, url, []byte(`{"data":{}}`))
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code, "an answered awakeable cannot be answered again")
}

func TestE2E_POST_v1_awakeables_resolve_notFound(t *testing.T) {
	t.Parallel()
	client, base := RequireE2E(t)

	// Arrange
	url := base + "/v1/awakeables/e2e-nonexistent-awakeable/resolve"
	body := []byte(`{"data":{"k":"v"}}`)

	// Act
	code, respBody, err := POSTJSON(client, url, body)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, code, "body=%s", string(respBody))
}

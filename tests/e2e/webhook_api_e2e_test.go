//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

const (
	fnRespond = "system/respond"
	goodOrder = `{"customer":{"id":"c1","tier":"gold","company":null},"items":[{"sku":"a","quantity":2,"price":10.5}]}`
)

type reply struct {
	status int
	header http.Header
	body   string
}

func (r reply) problems(t *testing.T) map[string]string {
	t.Helper()
	var body struct {
		Code     string              `json:"code"`
		Problems []fuse.FieldProblem `json:"problems"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.body), &body), r.body)
	require.Equal(t, fuse.CodeInvalidInput, body.Code)
	found := map[string]string{}
	for _, p := range body.Problems {
		found[p.Field] = p.Message
	}
	return found
}

// callHook calls a webhook with headers given as name and value pairs. It never sends E2E_API_KEY.
func callHook(t *testing.T, base, method, path, body string, headers ...string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+"/v1/hooks"+path, strings.NewReader(body))
	require.NoError(t, err)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := (&http.Client{Timeout: HTTPClientTimeout}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return reply{status: resp.StatusCode, header: resp.Header, body: string(content)}
}

func postHook(t *testing.T, path, body string, headers ...string) reply {
	t.Helper()
	_, base := RequireE2E(t)
	return callHook(t, base, http.MethodPost, path, body, append([]string{"Content-Type", "application/json"}, headers...)...)
}

func saveHook(t *testing.T, schema fuse.Schema, hook fuse.WebhookTrigger) string {
	t.Helper()
	hook.Path = "/" + schema.ID
	schema.TriggerConfig = &fuse.TriggerConfig{Type: "webhook", Webhook: &hook}
	_, err := featureClient(t).UpsertSchema(t.Context(), schema.ID, schema)
	require.NoError(t, err)
	return hook.Path
}

func saveOrderAPI(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(WorkflowsDirForTests(t), "order-quote-api-example.json"))
	require.NoError(t, err)
	_, err = featureClient(t).UpsertSchemaJSON(t.Context(), "order-quote-api-example", raw)
	require.NoError(t, err)
}

func TestE2E_webhookAPI_answersWithTheResult(t *testing.T) {
	saveOrderAPI(t)

	got := postHook(t, "/order-quotes?currency=BRL", goodOrder)

	require.Equal(t, http.StatusCreated, got.status, got.body)
	assert.JSONEq(t, `{"customer":"c1","currency":"BRL","total":18.9}`, got.body)
}

func TestE2E_webhookAPI_namesEveryProblem(t *testing.T) {
	saveOrderAPI(t)

	got := postHook(t, "/order-quotes?currency=EUR",
		`{"customer":{"id":1,"tier":"silver"},"items":[{"sku":"a","quantity":"10","price":true,"color":"red"}],"extra":1}`)

	require.Equal(t, http.StatusBadRequest, got.status, got.body)
	problems := got.problems(t)
	assert.Len(t, problems, 7, got.body)
	assert.Equal(t, `must be an integer, got the text "10"`, problems["items.0.quantity"])
	for _, field := range []string{"customer.id", "customer.tier", "items.0.price", "items.0.color", "extra", "query.currency"} {
		assert.Contains(t, problems, field)
	}
}

func TestE2E_webhookAPI_takesOnlyJSONAndItsMethod(t *testing.T) {
	saveOrderAPI(t)
	_, base := RequireE2E(t)
	tests := []struct {
		name, method, body, contentType string
		want                            int
	}{
		{"form upload", http.MethodPost, "--b\r\n\r\nx\r\n--b--", "multipart/form-data; boundary=b", http.StatusUnsupportedMediaType},
		{"binary", http.MethodPost, "\x00\x01", "application/octet-stream", http.StatusUnsupportedMediaType},
		{"JSON without saying so", http.MethodPost, goodOrder, "", http.StatusUnsupportedMediaType},
		{"broken JSON", http.MethodPost, `{"a":`, "application/json", http.StatusBadRequest},
		{"a list", http.MethodPost, `[]`, "application/json", http.StatusBadRequest},
		{"no body", http.MethodPost, "", "", http.StatusBadRequest},
		{"too large", http.MethodPost, `"` + strings.Repeat("a", 1<<20) + `"`, "application/json", http.StatusRequestEntityTooLarge},
		{"other method", http.MethodPut, goodOrder, "application/json", http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := callHook(t, base, tt.method, "/order-quotes?currency=USD", tt.body, "Content-Type", tt.contentType)

			assert.Equal(t, tt.want, got.status, got.body)
		})
	}
}

func TestE2E_webhookAPI_passesHeadersAndKeepsCredentialsOut(t *testing.T) {
	// Arrange
	c := featureClient(t)
	path := saveHook(t, chain("hook-headers", step{"answer", fnRespond, inputs{"body": from("start")}}), fuse.WebhookTrigger{
		Method:  http.MethodPut,
		Request: &fuse.WebhookRequest{Headers: &fuse.WebhookHeaders{Names: []string{"X-Request-Id"}}},
		Reply:   &fuse.WebhookReply{Headers: map[string]string{"X-Unused": "1"}},
	})
	_, base := RequireE2E(t)

	// Act
	got := callHook(t, base, http.MethodPut, path+"?page=2&access_token=hidden-query", `{"a":1}`, "Content-Type", "application/json",
		"X-Request-Id", "r-1", "Authorization", "Bearer hidden-header", "X-Other", "hidden-other")

	// Assert
	require.Equal(t, http.StatusOK, got.status, got.body)
	assert.JSONEq(t, `{"a":1,"httpRequest":{"method":"PUT","path":"`+path+`","query":{"page":"2"},"headers":{"x-request-id":"r-1"}}}`, got.body)
	runs, err := c.ListExecutions(t.Context(), "e2e-feature-hook-headers", fuse.ListExecutionsOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, runs.Items)
	for _, item := range runs.Items {
		trace, err := c.GetWorkflowTrace(t.Context(), item.WorkflowID)
		if fuse.IsNotFound(err) {
			continue // stored when the workflow ends, a moment after the reply
		}
		require.NoError(t, err)
		assert.NotContains(t, toJSON(t, trace), "hidden-")
	}
}

func TestE2E_webhookAPI_auth(t *testing.T) {
	// Arrange
	c := featureClient(t)
	_, err := c.UpsertCredential(t.Context(), "e2e-hook", "", fuse.UpsertCredentialRequest{Type: "generic", Fields: map[string]string{"token": "s3cret-token"}})
	require.NoError(t, err)
	key := func(scope string) string {
		created, err := c.CreateAPIKey(t.Context(), fuse.CreateAPIKeyRequest{Name: "e2e hook " + scope, Scopes: []string{scope}})
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.RevokeAPIKey(context.WithoutCancel(t.Context()), created.ID) })
		return created.Key
	}
	readKey, writeKey := key(fuse.ScopeRead), key(fuse.ScopeWrite)
	answer := step{"answer", fnRespond, inputs{"body": "ok"}}
	bearer := saveHook(t, chain("hook-bearer", answer), fuse.WebhookTrigger{
		Auth: &fuse.WebhookAuth{Type: fuse.WebhookAuthBearer, Token: "{{credential:e2e-hook.token}}"}, Reply: &fuse.WebhookReply{},
	})
	apiKey := saveHook(t, chain("hook-key", answer), fuse.WebhookTrigger{
		Auth: &fuse.WebhookAuth{Type: fuse.WebhookAuthAPIKey}, Reply: &fuse.WebhookReply{},
	})
	signed := saveHook(t, chain("hook-signed", answer), fuse.WebhookTrigger{
		Auth: &fuse.WebhookAuth{Type: fuse.WebhookAuthSignature}, Secret: "{{credential:e2e-hook.token}}", Reply: &fuse.WebhookReply{},
	})
	tests := []struct {
		name, path string
		headers    []string
		want       int
	}{
		{"bearer, none", bearer, nil, http.StatusUnauthorized},
		{"bearer, wrong", bearer, []string{"Authorization", "Bearer nope"}, http.StatusUnauthorized},
		{"bearer, right", bearer, []string{"Authorization", "Bearer s3cret-token"}, http.StatusOK},
		{"key, none", apiKey, nil, http.StatusUnauthorized},
		{"key, wrong", apiKey, []string{"Authorization", "Bearer nope"}, http.StatusUnauthorized},
		{"key, read only", apiKey, []string{"Authorization", "Bearer " + readKey}, http.StatusForbidden},
		{"key, right", apiKey, []string{"Authorization", "Bearer " + writeKey}, http.StatusOK},
		{"signature, none", signed, nil, http.StatusUnauthorized},
		{"signature, wrong", signed, []string{"X-Hub-Signature-256", "sha256=00"}, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := postHook(t, tt.path, `{}`, tt.headers...)

			assert.Equal(t, tt.want, got.status, got.body)
			assert.NotContains(t, got.body, "s3cret-token")
		})
	}
}

func TestE2E_webhookAPI_answersLaterForALongRun(t *testing.T) {
	// Arrange: the sleep is longer than the wait, so there is nothing to wait for
	c := featureClient(t)
	path := saveHook(t, chain("hook-long",
		step{"pause", "system/sleep", inputs{"duration": "4s"}}, step{"total", fnSum, inputs{"values": []int{1, 2}}},
	), fuse.WebhookTrigger{Reply: &fuse.WebhookReply{Wait: "2s"}})
	start := time.Now()

	// Act
	got := postHook(t, path, `{}`)

	// Assert
	require.Equal(t, http.StatusAccepted, got.status, got.body)
	assert.Less(t, time.Since(start), 2*time.Second, "a parked workflow is answered at once")
	var pending fuse.WorkflowResult
	require.NoError(t, json.Unmarshal([]byte(got.body), &pending))
	assert.Contains(t, got.header.Get("Location"), "/v1/workflows/"+pending.WorkflowID+"/result")
	assert.Equal(t, got.header.Get("Location"), pending.ResultURL)

	require.Eventually(t, func() bool {
		result, err := c.GetWorkflowResult(t.Context(), pending.WorkflowID, 10*time.Second)
		return err == nil && result.Status == finished && toJSON(t, result.Output) == `{"sum":3}`
	}, DefaultStatusTimeout, 200*time.Millisecond)
}

func TestE2E_webhookAPI_answersBeforeTheWorkflowEnds(t *testing.T) {
	path := saveHook(t, chain("hook-early",
		step{"answer", fnRespond, inputs{"status": 202, "body": inputs{"accepted": true}, "headers": inputs{"X-Queue": "a"}}},
		step{"pause", "system/sleep", inputs{"duration": "3s"}},
	), fuse.WebhookTrigger{Reply: &fuse.WebhookReply{}})
	start := time.Now()

	got := postHook(t, path, `{}`)

	assert.Equal(t, http.StatusAccepted, got.status, got.body)
	assert.JSONEq(t, `{"accepted":true}`, got.body)
	assert.Equal(t, "a", got.header.Get("X-Queue"))
	assert.Less(t, time.Since(start), 3*time.Second)
}

func TestE2E_webhookAPI_hidesWhyAWorkflowFailed(t *testing.T) {
	path := saveHook(t, chain("hook-fails", step{"total", fnSum, inputs{"values": "internal-detail"}}), fuse.WebhookTrigger{Reply: &fuse.WebhookReply{}})

	got := postHook(t, path, `{}`)

	assert.Equal(t, http.StatusInternalServerError, got.status)
	assert.Contains(t, got.body, "WORKFLOW_FAILED")
	assert.NotContains(t, got.body, "total")
}

func TestE2E_typedWorkflow_resultMustFitTheOutput(t *testing.T) {
	// Arrange
	c := featureClient(t)
	schema := chain("typed-output", step{"total", fnSum, inputs{"values": []int{1, 2}}})
	schema.Output = &fuse.OutputContract{Value: "total.sum", DataContract: fuse.DataContract{Schema: json.RawMessage(`{"type":"string"}`)}}
	_, err := c.UpsertSchema(t.Context(), schema.ID, schema)
	require.NoError(t, err)

	// Act
	got, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID, Wait: "10s"})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "error", got.Status)
	assert.Contains(t, got.Error, "does not fit the output of the workflow: must be text, got the number 3")
	assert.Nil(t, got.Output)
}

func TestE2E_typedWorkflow_checksTheInputHoweverItStarts(t *testing.T) {
	// Arrange
	c := featureClient(t)
	child := chain("typed-child", step{"total", fnSum, inputs{"values": from("start.values")}})
	child.Input = &fuse.DataContract{Schema: json.RawMessage(`{"type":"object","required":["values"],"properties":{"values":{"type":"array","items":{"type":"number"}}}}`)}
	_, err := c.UpsertSchema(t.Context(), child.ID, child)
	require.NoError(t, err)
	parent := chain("typed-parent", step{"child", "system/subworkflow", inputs{"schemaId": child.ID, "async": false, "input": inputs{"values": []string{"x"}}}})
	_, err = c.UpsertSchema(t.Context(), parent.ID, parent)
	require.NoError(t, err)

	// Act
	_, directErr := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: child.ID, Input: map[string]any{"value": 1}})
	good, goodErr := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: child.ID, Input: map[string]any{"values": []int{2, 3}}, Wait: "10s"})
	bySubWorkflow, parentErr := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: parent.ID, Wait: "10s"})

	// Assert
	var refused *fuse.APIError
	require.ErrorAs(t, directErr, &refused)
	assert.Equal(t, http.StatusBadRequest, refused.StatusCode)
	assert.Len(t, refused.Problems, 2)
	require.NoError(t, goodErr)
	assert.Equal(t, finished, good.Status)
	assert.Equal(t, map[string]any{"sum": float64(5)}, good.Output)
	require.NoError(t, parentErr)
	childResult, _ := bySubWorkflow.Output.(map[string]any)
	assert.Equal(t, "error", childResult["status"], "the parent goes on with the state of the child")
}

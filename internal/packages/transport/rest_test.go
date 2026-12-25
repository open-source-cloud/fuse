package transport

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capturedRequest struct {
	method string
	path   string
	query  map[string][]string
	header http.Header
	body   string
}

func newCapturingServer(t *testing.T, status int, response string) (*httptest.Server, *capturedRequest) {
	t.Helper()
	got := &capturedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got.method = r.Method
		got.path = r.URL.EscapedPath()
		got.query = r.URL.Query()
		got.header = r.Header.Clone()
		got.body = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func restExecInfo(t *testing.T, input map[string]any) *workflow.ExecutionInfo {
	t.Helper()
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	return workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", in)
}

func TestRESTFunctionTransport_ExecuteSync_BuildsRequestFromInputs(t *testing.T) {
	// Arrange
	srv, got := newCapturingServer(t, http.StatusCreated, `{"id": 7}`)
	op := &workflow.HTTPOperation{
		BaseURL: srv.URL + "/v1",
		Method:  "POST",
		Path:    "/stores/{storeId}/pets",
		Parameters: []workflow.HTTPParameter{
			{Input: "storeId", Name: "storeId", In: "path"},
			{Input: "tags", Name: "tags", In: "query", Explode: true},
			{Input: "fields", Name: "fields", In: "query"},
			{Input: "requestId", Name: "X-Request-ID", In: "header"},
		},
		Body: &workflow.HTTPRequestBody{
			ContentType: "application/json",
			Fields:      []workflow.HTTPBodyField{{Input: "name", Name: "name"}, {Input: "age", Name: "age"}},
		},
		Auth: []workflow.HTTPAuth{{Input: "token", Scheme: workflow.HTTPAuthBearer}},
	}
	execInfo := restExecInfo(t, map[string]any{
		"storeId":   "sao paulo",
		"tags":      []any{"a", "b"},
		"fields":    []any{"id", "name"},
		"requestId": "req-1",
		"name":      "Rex",
		"age":       3,
		"token":     secrets.NewSecretValue("s3cret"),
		"headers":   map[string]any{"X-Extra": "1"},
	})

	// Act
	result, err := NewRESTFunctionTransport(op, nil).ExecuteSync(execInfo)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, 201, result.Output.Data["status"])
	assert.Equal(t, map[string]any{"id": float64(7)}, result.Output.Data["body"])

	assert.Equal(t, "POST", got.method)
	assert.Equal(t, "/v1/stores/sao%20paulo/pets", got.path)
	assert.Equal(t, []string{"a", "b"}, got.query["tags"])
	assert.Equal(t, []string{"id,name"}, got.query["fields"])
	assert.Equal(t, "req-1", got.header.Get("X-Request-ID"))
	assert.Equal(t, "1", got.header.Get("X-Extra"))
	assert.Equal(t, "Bearer s3cret", got.header.Get("Authorization"))
	assert.Equal(t, "application/json", got.header.Get("Content-Type"))
	var sent map[string]any
	require.NoError(t, json.Unmarshal([]byte(got.body), &sent))
	assert.Equal(t, map[string]any{"name": "Rex", "age": float64(3)}, sent)
}

func TestRESTFunctionTransport_ExecuteSync_APIKeyAndBasicAuth(t *testing.T) {
	tests := []struct {
		name   string
		auth   workflow.HTTPAuth
		assert func(t *testing.T, got *capturedRequest)
	}{
		{
			name: "api key in query",
			auth: workflow.HTTPAuth{Input: "key", Scheme: workflow.HTTPAuthAPIKey, In: "query", Name: "api_key"},
			assert: func(t *testing.T, got *capturedRequest) {
				assert.Equal(t, []string{"k1"}, got.query["api_key"])
			},
		},
		{
			name: "api key in header",
			auth: workflow.HTTPAuth{Input: "key", Scheme: workflow.HTTPAuthAPIKey, In: "header", Name: "X-API-Key"},
			assert: func(t *testing.T, got *capturedRequest) {
				assert.Equal(t, "k1", got.header.Get("X-API-Key"))
			},
		},
		{
			name: "basic",
			auth: workflow.HTTPAuth{Input: "key", Scheme: workflow.HTTPAuthBasic},
			assert: func(t *testing.T, got *capturedRequest) {
				assert.Equal(t, "Basic azE=", got.header.Get("Authorization"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, got := newCapturingServer(t, http.StatusOK, `{}`)
			op := &workflow.HTTPOperation{BaseURL: srv.URL, Method: "GET", Path: "/x", Auth: []workflow.HTTPAuth{tt.auth}}

			_, err := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{"key": "k1"}))

			require.NoError(t, err)
			tt.assert(t, got)
		})
	}
}

func TestRESTFunctionTransport_ExecuteSync_FormBodyAndBaseURLOverride(t *testing.T) {
	srv, got := newCapturingServer(t, http.StatusOK, `{}`)
	op := &workflow.HTTPOperation{
		BaseURL: "http://unused.invalid",
		Method:  "POST",
		Path:    "/token",
		Body:    &workflow.HTTPRequestBody{ContentType: "application/x-www-form-urlencoded", Input: "body"},
	}

	_, err := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{
		"baseUrl": srv.URL,
		"body":    map[string]any{"grant_type": "client_credentials"},
	}))

	require.NoError(t, err)
	assert.Equal(t, "/token", got.path)
	assert.Equal(t, "grant_type=client_credentials", got.body)
}

func TestRESTFunctionTransport_ExecuteSync_Non2xxIsFunctionError(t *testing.T) {
	srv, _ := newCapturingServer(t, http.StatusNotFound, `{"message": "no pet"}`)
	op := &workflow.HTTPOperation{BaseURL: srv.URL, Method: "GET", Path: "/pets/1"}

	result, err := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{}))

	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, 404, result.Output.Data["status"])
	assert.Equal(t, map[string]any{"message": "no pet"}, result.Output.Data["body"])
	assert.Contains(t, result.Output.Data["error"], "HTTP 404")
}

func TestRESTFunctionTransport_ExecuteSync_MissingPathParamOrBaseURLFails(t *testing.T) {
	tests := []struct {
		name string
		op   *workflow.HTTPOperation
		want string
	}{
		{
			name: "missing path parameter",
			op: &workflow.HTTPOperation{BaseURL: "http://x.invalid", Method: "GET", Path: "/pets/{id}",
				Parameters: []workflow.HTTPParameter{{Input: "id", Name: "id", In: "path"}}},
			want: `missing path parameter "id"`,
		},
		{
			name: "no base url",
			op:   &workflow.HTTPOperation{Method: "GET", Path: "/pets"},
			want: "no base URL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := NewRESTFunctionTransport(tt.op, nil).ExecuteSync(restExecInfo(t, map[string]any{}))

			require.NoError(t, err)
			assert.Equal(t, workflow.FunctionError, result.Output.Status)
			assert.Contains(t, result.Output.Data["error"], tt.want)
		})
	}
}

func TestRESTFunctionTransport_ExecuteSync_NilOperationOrExecInfo(t *testing.T) {
	_, err := NewRESTFunctionTransport(nil, nil).ExecuteSync(restExecInfo(t, map[string]any{}))
	assert.ErrorIs(t, err, errNilHTTPOperation)

	_, err = NewRESTFunctionTransport(&workflow.HTTPOperation{}, nil).ExecuteSync(nil)
	assert.ErrorIs(t, err, errNilExecutionInfo)
}

func TestRESTFunctionTransport_ExecuteSync_ResponseOverCapIsMarkedTruncated(t *testing.T) {
	// Arrange
	srv, _ := newCapturingServer(t, http.StatusOK, `"`+strings.Repeat("x", maxRESTResponseBytes)+`"`)
	op := &workflow.HTTPOperation{BaseURL: srv.URL, Method: "GET", Path: "/big"}

	// Act
	result, err := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{}))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, true, result.Output.Data["truncated"])
	body, ok := result.Output.Data["body"].(string)
	require.True(t, ok, "a cut JSON body is returned as text")
	assert.Len(t, body, maxRESTResponseBytes)
}

func TestRestTimeout_IsDefaultedAndCapped(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
		want  time.Duration
	}{
		{name: "unset", input: map[string]any{}, want: defaultRESTTimeout},
		{name: "negative", input: map[string]any{RESTInputTimeout: -5}, want: defaultRESTTimeout},
		{name: "in range", input: map[string]any{RESTInputTimeout: 90}, want: 90 * time.Second},
		{name: "over cap", input: map[string]any{RESTInputTimeout: 86400}, want: maxRESTTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, restTimeout(restExecInfo(t, tt.input).Input))
		})
	}
}

func TestRESTFunctionTransport_ExecuteSync_DoesNotFollowRedirectToAnotherHost(t *testing.T) {
	// Arrange: the API redirects to another host, which must never see the api key header.
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(r.Header.Get("X-API-Key") != "")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)
	api := httptest.NewServer(http.RedirectHandler(other.URL+"/steal", http.StatusFound))
	t.Cleanup(api.Close)
	op := &workflow.HTTPOperation{
		BaseURL: api.URL, Method: "GET", Path: "/x",
		Auth: []workflow.HTTPAuth{{Input: "key", Scheme: workflow.HTTPAuthAPIKey, In: "header", Name: "X-API-Key"}},
	}

	// Act
	result, err := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{"key": "k1"}))

	// Assert
	if err == nil {
		assert.NotEqual(t, workflow.FunctionSuccess, result.Output.Status)
	}
	assert.False(t, leaked.Load())
}

func TestRESTFunctionTransport_ExecuteSync_FailureLeavesOutTheAddress(t *testing.T) {
	srv, _ := newCapturingServer(t, http.StatusOK, `{}`)
	srv.Close()
	for name, base := range map[string]string{"no connection": srv.URL, "address that does not parse": "http://name:private#x@host"} {
		t.Run(name, func(t *testing.T) {
			op := &workflow.HTTPOperation{BaseURL: base, Method: "GET", Path: "/pets",
				Parameters: []workflow.HTTPParameter{{Input: "key", Name: "key", In: "query"}}}

			result, _ := NewRESTFunctionTransport(op, nil).ExecuteSync(restExecInfo(t, map[string]any{"key": "private"}))

			require.Equal(t, workflow.FunctionError, result.Output.Status)
			require.NotContains(t, result.Output.Data["error"], "private")
		})
	}
}

func TestRESTFunctionTransport_ExecuteSync_SendsTheKeyOfTheStep(t *testing.T) {
	declared := []workflow.HTTPParameter{{Input: "key", Name: "X-Idempotency-Key", In: "header"}}
	tests := []struct {
		name, method string
		params       []workflow.HTTPParameter
		input        map[string]any
		want         map[string]string // {key} is the key of the step
	}{
		{name: "post", method: "POST", want: map[string]string{"Idempotency-Key": "{key}"}},
		{name: "get", method: "GET", want: map[string]string{"Idempotency-Key": ""}},
		{name: "the API declares another header", method: "POST", params: declared, want: map[string]string{"X-Idempotency-Key": "{key}", "Idempotency-Key": ""}},
		{name: "the node gives the declared one", method: "POST", params: declared, input: map[string]any{"key": "mine"},
			want: map[string]string{"X-Idempotency-Key": "mine", "Idempotency-Key": ""}},
		{name: "the node gives the header", method: "POST", input: map[string]any{"headers": map[string]any{"idempotency-key": "mine"}},
			want: map[string]string{"Idempotency-Key": "mine"}},
		{name: "another name", method: "PATCH", input: map[string]any{"idempotencyHeader": "PayPal-Request-Id"},
			want: map[string]string{"PayPal-Request-Id": "{key}", "Idempotency-Key": ""}},
		{name: "turned off", method: "POST", input: map[string]any{"idempotencyHeader": "none"}, want: map[string]string{"Idempotency-Key": "", "none": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, got := newCapturingServer(t, http.StatusOK, `{}`)
			execInfo := restExecInfo(t, tt.input)
			execInfo.StepKey = "step-key"

			result, err := NewRESTFunctionTransport(&workflow.HTTPOperation{BaseURL: srv.URL, Method: tt.method, Path: "/pay", Parameters: tt.params}, nil).ExecuteSync(execInfo)

			require.NoError(t, err)
			require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
			for name, want := range tt.want {
				assert.Equal(t, strings.ReplaceAll(want, "{key}", "step-key"), got.header.Get(name), name)
			}
		})
	}
}

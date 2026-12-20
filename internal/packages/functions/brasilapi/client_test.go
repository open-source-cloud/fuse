package brasilapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/brasilapi"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capturedRequest struct {
	method    string
	path      string
	rawPath   string
	query     string
	userAgent string
}

func newTestServer(t *testing.T, status int, body string) (*httptest.Server, *capturedRequest) {
	t.Helper()
	captured := &capturedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.method = r.Method
		captured.path = r.URL.Path
		captured.rawPath = r.URL.EscapedPath()
		captured.query = r.URL.RawQuery
		captured.userAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, captured
}

func run(t *testing.T, baseURL, functionID string, input map[string]any) workflow.FunctionResult {
	t.Helper()
	pkg := brasilapi.NewWithClient(baseURL, &http.Client{Timeout: 5 * time.Second})

	var fn workflow.Function
	for _, f := range pkg.Functions {
		if f.ID == functionID {
			fn = f.Function
		}
	}
	require.NotNil(t, fn, "function %s not found", functionID)

	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)

	result, err := fn(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "exec", Input: in})
	require.NoError(t, err)
	assert.False(t, result.Async)
	return result
}

func TestFunction_CEPFillsPathAndDecodesObject(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `{"cep":"01001000","state":"SP","city":"São Paulo"}`)

	result := run(t, srv.URL, "cep-v2", map[string]any{"cep": "01001000"})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, http.MethodGet, req.method)
	assert.Equal(t, "/cep/v2/01001000", req.path)
	assert.NotEmpty(t, req.userAgent)
	assert.Equal(t, http.StatusOK, result.Output.Data["status"])
	data, ok := result.Output.Data["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "SP", data["state"])
}

func TestFunction_ListEndpointDecodesArray(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `[{"code":1,"name":"BCO DO BRASIL S.A."},{"code":237,"name":"BCO BRADESCO S.A."}]`)

	result := run(t, srv.URL, "banks-list", map[string]any{})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, "/banks/v1", req.path)
	data, ok := result.Output.Data["data"].([]any)
	require.True(t, ok)
	assert.Len(t, data, 2)
}

func TestFunction_NumericInputsAreFormattedWithoutDecimals(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `[]`)

	result := run(t, srv.URL, "fipe-years", map[string]any{
		"vehicleType":       "carros",
		"makerCode":         float64(21),
		"modelCode":         4828,
		"tabela_referencia": float64(320),
	})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, "/fipe/anos/v1/carros/21/4828", req.path)
	assert.Equal(t, "tabela_referencia=320", req.query)
}

func TestFunction_QueryParamsSkipEmptyOptionalValues(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `[]`)

	result := run(t, srv.URL, "business-days", map[string]any{
		"dataInicial":              "2026-12-01",
		"dataFinal":                "2026-12-31",
		"incluirFeriadosNacionais": true,
	})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, "/diasuteis/v1", req.path)
	assert.Equal(t, "dataFinal=2026-12-31&dataInicial=2026-12-01&incluirFeriadosNacionais=true", req.query)

	result = run(t, srv.URL, "brokers-list", map[string]any{})
	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Empty(t, req.query)
}

func TestFunction_PathValuesAreEscaped(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `[]`)

	result := run(t, srv.URL, "cptec-cities-search", map[string]any{"name": "São Paulo/SP"})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, "/cptec/v1/cidade/S%C3%A3o%20Paulo%2FSP", req.rawPath)
}

func TestFunction_MissingRequiredParamFailsWithoutCallingAPI(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `{}`)

	result := run(t, srv.URL, "cnpj", map[string]any{})

	require.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Contains(t, result.Output.Data["error"], "cnpj")
	assert.Empty(t, req.method, "the API must not be called")
}

func TestFunction_ErrorStatusReturnsBrasilAPIMessage(t *testing.T) {
	srv, _ := newTestServer(t, http.StatusNotFound, `{"name":"CepPromiseError","message":"Todos os serviços de CEP retornaram erro.","type":"service_error"}`)

	result := run(t, srv.URL, "cep-v1", map[string]any{"cep": "00000000"})

	require.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, "Todos os serviços de CEP retornaram erro.", result.Output.Data["error"])
	assert.Equal(t, http.StatusNotFound, result.Output.Data["status"])
	assert.NotNil(t, result.Output.Data["data"])
}

func TestFunction_ErrorStatusWithoutMessageUsesStatus(t *testing.T) {
	srv, _ := newTestServer(t, http.StatusBadGateway, `upstream down`)

	result := run(t, srv.URL, "status", map[string]any{})

	require.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, "brasilapi returned status 502", result.Output.Data["error"])
	assert.Equal(t, "upstream down", result.Output.Data["data"])
}

func TestFunction_UnreachableAPIReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	baseURL := srv.URL
	srv.Close()

	result := run(t, baseURL, "pix-participants", map[string]any{})

	require.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.NotEmpty(t, result.Output.Data["error"])
}

func TestFunction_BaseURLTrailingSlashIsIgnored(t *testing.T) {
	srv, req := newTestServer(t, http.StatusOK, `{}`)

	result := run(t, srv.URL+"/", "rates-get", map[string]any{"sigla": "SELIC"})

	require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Equal(t, "/taxas/v1/SELIC", req.path)
}

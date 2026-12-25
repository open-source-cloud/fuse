package http_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"

	fusehttp "github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestRequestFunction_FailureSaysOnlyWhatWentWrong(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tests := []struct{ name, host, want string }{
		{"no connection", closed.URL, "refused"},
		{"address that does not parse", "http://name:private#x@host", "not a valid URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := log.Logger
			log.Logger = zerolog.New(&logged)
			t.Cleanup(func() { log.Logger = previous })
			input, err := workflow.NewFunctionInputWith(map[string]any{
				"host": tt.host, "path": "/private-path?q=private-query", "method": "POST",
				"body": "private-body", "headers": map[string]any{"X-Test": "private-header"},
			})
			require.NoError(t, err)

			result, err := fusehttp.RequestFunction(workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", input))

			require.NoError(t, err)
			require.Equal(t, workflow.FunctionError, result.Output.Status)
			require.Contains(t, result.Output.Data["error"], tt.want)
			require.NotContains(t, result.Output.Data["error"], "private")
			require.Contains(t, logged.String(), "HTTP request failed")
			require.NotContains(t, logged.String(), "private")
		})
	}
}

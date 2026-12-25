package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/open-source-cloud/fuse/internal/services"
)

func TestShouldSkipExampleWorkflow_CI(t *testing.T) {
	t.Parallel()
	assert.True(t, shouldSkipExampleWorkflow("github-request-example.json", []byte(`{"id":"x"}`)))
	assert.False(t, shouldSkipExampleWorkflow("smallest-test.json", []byte(`{"id":"smallest"}`)))
	assert.True(t, shouldSkipExampleWorkflow("sleep-test.json", []byte(`"function": "fuse/pkg/logic/timer/foo"`)))
	assert.True(t, shouldSkipExampleWorkflow("ai-agent-example.json", []byte(`"function": "fuse/pkg/ai/agent"`)))
	assert.True(t, shouldSkipExampleWorkflow("ai-chat-example.json", []byte(`"function": "fuse/pkg/ai/chat"`)))
	assert.True(t, shouldSkipExampleWorkflow("brasilapi-cep-example.json", []byte(`"function": "fuse/pkg/brasilapi/cep-v2"`)))
	assert.True(t, shouldSkipExampleWorkflow("browser-scrape-example.json", []byte(`"function": "browser/playwright/run"`)))
}

func TestSeedExamples_HasWhatItsServicesNeed(t *testing.T) {
	require.NoError(t, fx.ValidateApp(seedExamplesModules(), fx.Invoke(func(services.PackageService, services.GraphService) {})))
}

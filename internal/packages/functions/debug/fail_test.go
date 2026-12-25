package debug_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/functions/debug"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestFailFunction_ErrorIsTheGivenMessageAlone(t *testing.T) {
	for name, tt := range map[string]struct{ message, want string }{
		"with a message":    {"The portal did not answer", "The portal did not answer"},
		"without a message": {"", "intentional failure 1/1"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			debug.ResetFailCounters()
			input, err := workflow.NewFunctionInputWith(map[string]any{"failCount": 1, "message": tt.message})
			require.NoError(t, err)

			// Act
			result, err := debug.FailFunction(&workflow.ExecutionInfo{WorkflowID: "w", ExecID: "e", Input: input})

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output.Data["error"])
		})
	}
}

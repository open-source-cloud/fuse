package workflow_test

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

type ctxKey struct{}

func TestExecutionInfoContext_DefaultsToBackground(t *testing.T) {
	info := workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "", nil)
	assert.Equal(t, context.Background(), info.Context())

	var nilInfo *workflow.ExecutionInfo
	assert.Equal(t, context.Background(), nilInfo.Context())
}

func TestExecutionInfoContext_ReturnsContextSetWithWithContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "node")

	info := workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "", nil).WithContext(ctx)

	assert.Equal(t, "node", info.Context().Value(ctxKey{}))
}

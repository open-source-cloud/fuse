package actors

import (
	"context"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// The limit of a workflow's schema must reach the models its functions open.
func TestWorkflowFuncAppliesTheSpendLimitOfItsWorkflow(t *testing.T) {
	// Arrange
	wfID, limit := workflow.NewID(), 1.0
	store := repositories.NewMemorySpendRepository()
	require.NoError(t, store.Add(spend.Charge{WorkflowID: wfID.String(), SchemaID: "orders", At: time.Now(), Cost: spend.FromFloat(limit)}))
	guard, err := spend.NewGuard(store, 0, 0, 0, nil)
	require.NoError(t, err)
	provider := llm.NewProvider(llm.Config{Name: llm.ProviderOpenRouter, BaseURL: "http://127.0.0.1:1", Model: "m"})
	models := spend.NewRegistry(llm.NewStaticRegistry(map[string]llm.Provider{llm.ProviderOpenRouter: provider}, llm.ProviderOpenRouter), guard)
	var callErr error
	worker, _ := traceCtxNewWorkflowFunc(t, traceCtxProvider(t), func(info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		callErr = callModel(info.Context(), models)
		return workflow.NewFunctionResultSuccess(), nil
	})
	msg := messaging.NewExecuteFunctionMessage(
		messaging.ExecutingWorkflow{ID: wfID, SchemaID: "orders", SpendLimit: &workflow.SpendLimitConfig{RunUSD: &limit}},
		&workflowactions.RunFunctionAction{ThreadID: 1, FunctionID: traceCtxFullFunctionID, FunctionExecID: workflow.NewExecID(1), Args: map[string]any{}},
		nil,
	)

	// Act
	err = worker.HandleMessage(gen.PID{}, msg)

	// Assert
	require.NoError(t, err)
	require.ErrorIs(t, callErr, spend.ErrLimitReached)
}

func callModel(ctx context.Context, models llm.Registry) error {
	provider, err := models.Default(ctx, "")
	if err != nil {
		return err
	}
	m, err := provider.Model(ctx, "")
	if err != nil {
		return err
	}
	for _, err := range m.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			return err
		}
	}
	return nil
}

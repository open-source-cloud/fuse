package ai

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// StructuredRequest asks a model for one object on behalf of a function of another package.
type StructuredRequest struct {
	// Function is the full function id, for usage metrics and error messages.
	Function string
	System   string
	Prompt   string
	Fields   []workflow.ParameterSchema
	// Check may refuse an answer that has the right fields. The model is then asked once more.
	Check func(map[string]any) error
}

// RunStructured asks the models named by the node's provider, model and fallbackModels inputs, off the
// worker pool. finish turns the answer into the node's output, to which model and usage are added.
func RunStructured(execInfo *workflow.ExecutionInfo, providers llm.Registry, usage UsageRecorder, req StructuredRequest, finish func(map[string]any) (map[string]any, error)) (workflow.FunctionResult, error) {
	choices, err := modelChoices(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(fmt.Errorf("%s: %w", req.Function, err))
	}
	fields := make([]field, len(req.Fields))
	for i, f := range req.Fields {
		fields[i] = field{ParameterSchema: f}
	}
	call := structuredCall{
		Function:    req.Function,
		Temperature: dataTemperatureFrom(execInfo.Input),
		System:      req.System,
		Contents:    userTurn(req.Prompt),
		Schema:      fields,
		Check:       req.Check,
	}
	transport.Go(execInfo, func() {
		answer, err := askModels(execInfo, providers, usage, choices, call)
		var out map[string]any
		if err == nil {
			out, err = finish(dropNulls(answer.object))
		}
		if err != nil {
			execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{
				"error": fmt.Sprintf("%s: %s", req.Function, err),
				"usage": usageMap(answer.usage),
			}))
			return
		}
		out["model"], out["usage"] = answer.model, usageMap(answer.usage)
		execInfo.Finish(workflow.NewFunctionSuccessOutput(out))
	})
	return workflow.NewFunctionResultAsync(), nil
}

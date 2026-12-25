package logic_test

import (
	"math"
	"sync"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTimerFunction tests the TimerFunction function with a timer of 1000ms
func TestTimerFunction(t *testing.T) {
	timer := 1000
	input, err := workflow.NewFunctionInputWith(map[string]any{
		"timer": timer,
	})
	if err != nil {
		t.Fatalf("failed to create function input: %s", err)
	}

	wg := sync.WaitGroup{}
	wg.Add(1)

	execInfo := &workflow.ExecutionInfo{
		WorkflowID: "test-workflow",
		ExecID:     "test-exec",
		Input:      input,
		Finish: func(output workflow.FunctionOutput) {
			defer wg.Done()
			if output.Status != workflow.FunctionSuccess {
				t.Fatalf("timer function should return success, got %s", output.Status)
			}
		},
	}

	result, err := logic.TimerFunction(execInfo)
	if err != nil {
		t.Fatalf("failed to execute timer function: %v", err)
	}

	if !result.Async {
		t.Fatalf("timer function should be async")
	}

	if result.Output.Status != workflow.FunctionSuccess {
		t.Fatalf("timer function should return success, got %s", result.Output.Status)
	}

	wg.Wait()
}

// A negative value made the ticker panic in a goroutine, which stopped the engine, and zero left the
// node waiting forever.
func TestTimerFunction_RefusesATimerThatIsNotPositive(t *testing.T) {
	for name, timer := range map[string]int{"negative": -1, "zero": 0, "longer than a duration can hold": math.MaxInt64} {
		t.Run(name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"timer": timer})
			require.NoError(t, err)
			info := workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "", input)

			result, err := logic.TimerFunction(info)

			require.NoError(t, err)
			assert.False(t, result.Async)
			assert.Equal(t, workflow.FunctionError, result.Output.Status)
			assert.Contains(t, result.Output.Data["error"], logic.ErrInvalidTimer.Error())
		})
	}
}

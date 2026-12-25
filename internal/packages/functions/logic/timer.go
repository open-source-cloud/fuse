package logic

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// TimerFunctionID is the id of the timer function
const TimerFunctionID = "timer"

// TimerFunctionMetadata returns the metadata of the timer function
func TimerFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Resumable: true,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "timer",
					Type:        "int",
					Required:    true,
					Validations: nil,
					Description: "Timer in ms",
					Default:     0,
				},
			},
			Edges: workflow.InputEdgeMetadata{
				Count:      0,
				Parameters: make([]workflow.ParameterSchema, 0),
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: make([]workflow.ParameterSchema, 0),
			Edges:      make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// ErrInvalidTimer is returned for a timer that is not a positive number of milliseconds
var ErrInvalidTimer = errors.New("timer must be a positive number of milliseconds")

// maxTimer is the longest wait a time.Duration can hold, in milliseconds
const maxTimer = math.MaxInt64 / int64(time.Millisecond)

// TimerFunction finishes the node after the given time
func TimerFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	timer := int64(execInfo.Input.GetInt("timer"))
	if timer <= 0 || timer > maxTimer {
		return workflow.NewFunctionResultError(fmt.Errorf("%w, got %d", ErrInvalidTimer, timer))
	}
	time.AfterFunc(time.Duration(timer)*time.Millisecond, func() {
		execInfo.Finish(workflow.NewFunctionSuccessOutput(nil))
	})
	return workflow.NewFunctionResultAsync(), nil
}

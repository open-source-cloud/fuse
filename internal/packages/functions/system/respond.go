package system

import (
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// RespondFunctionID respond function ID
const RespondFunctionID = "respond"

// RespondFullFunctionID is the full function ID for system/respond
const RespondFullFunctionID = PackageID + "/" + RespondFunctionID

const defaultRespondStatus = 200

var (
	errRespondStatus  = errors.New("status must be a whole number from 200 to 599")
	errRespondHeaders = errors.New("headers must be an object of texts")
)

// RespondFunctionMetadata returns the metadata of the respond function
func RespondFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			// Without it an edge could only map outputs that a node declares, and not a field inside
			// one, such as "ask.data.color".
			CustomParameters: true,
			Parameters: []workflow.ParameterSchema{
				{Name: "status", Type: "int", Required: false, Description: "HTTP status of the reply (default 200)", Default: defaultRespondStatus},
				{Name: "headers", Type: "map", Required: false, Description: "HTTP headers of the reply"},
				{Name: "body", Type: "any", Required: false, Description: "Body of the reply, sent as JSON"},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "status", Type: "int", Description: "HTTP status of the reply"},
				{Name: "headers", Type: "map", Description: "HTTP headers of the reply"},
				{Name: "body", Type: "any", Description: "Body of the reply"},
			},
		},
	}
}

// RespondFunction answers whoever waits for the workflow, which then goes on. The engine sends the
// reply when it stores the output of this node.
func RespondFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	status, err := respondStatus(execInfo.Input.Get("status"))
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	output := map[string]any{"status": status, "body": execInfo.Input.Get("body")}
	switch headers := execInfo.Input.Get("headers").(type) {
	case nil:
	case map[string]any:
		texts := make(map[string]any, len(headers))
		for name, value := range headers {
			texts[name] = fmt.Sprint(value)
		}
		output["headers"] = texts
	default:
		return workflow.NewFunctionResultError(errRespondHeaders)
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

func respondStatus(value any) (int, error) {
	status := defaultRespondStatus
	switch v := value.(type) {
	case nil:
	case int:
		status = v
	case int64:
		status = int(v)
	case float64:
		status = int(v)
		if float64(status) != v {
			return 0, errRespondStatus
		}
	default:
		return 0, errRespondStatus
	}
	if status < 200 || status > 599 {
		return 0, errRespondStatus
	}
	return status, nil
}

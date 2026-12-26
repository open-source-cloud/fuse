package actors

import (
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// eventDepth is the field of the trigger input that counts how many workflows in a row were started by
// the end of the one before.
const eventDepth = "depth"

// eventDetails are the fields that say what a run did. Only a workflow that names the one it follows
// gets them.
var eventDetails = []string{"output", "nodeId", "error", "metadata"}

// runEndEvent is the trigger input of a workflow that follows another one.
func runEndEvent(wf *internalworkflow.Workflow, saved map[string]string, failedNode, reason string) map[string]any {
	schema := wf.Schema()
	metadata := make(map[string]any, len(saved))
	for name, value := range saved {
		metadata[name] = value
	}
	data := map[string]any{
		"workflowId":   wf.ID().String(),
		"schemaId":     schema.ID,
		"workflowName": schema.Name,
		"environment":  wf.Environment(),
		"status":       wf.State().String(),
		"output":       nil,
		"nodeId":       "",
		"error":        "",
		"metadata":     metadata,
		eventDepth:     startedDepth(wf) + 1,
	}
	switch wf.State() {
	case internalworkflow.StateFinished:
		data["output"] = schema.Result(wf.AggregatedOutputSnapshot())
	case internalworkflow.StateError:
		data["nodeId"], data["error"] = failedNode, reason
	default:
	}
	return data
}

// startedDepth returns the depth of the event that started a workflow, or 0 when it was not an event.
func startedDepth(wf *internalworkflow.Workflow) int {
	trigger := wf.Schema().TriggerConfig
	if trigger == nil || trigger.Type != internalworkflow.TriggerEvent {
		return 0
	}
	input, _ := internalworkflow.TriggerInput(wf.Journal().Entries())
	switch depth := input[eventDepth].(type) {
	case int:
		return depth
	case float64: // read back from the database
		return int(depth)
	default:
		return 0
	}
}

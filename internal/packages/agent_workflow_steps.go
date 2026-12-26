package packages

import (
	"cmp"
	"slices"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/debug"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// flowSteps are the functions that only decide how a workflow goes on. A workflow written by an agent
// may use them although they are not tools (ADR-0112). The functions of the data packages come on top.
var flowSteps = map[string]string{
	debug.PackageID + "/" + debug.NilFunctionID: "The trigger of a workflow: gives the input of the run to the next nodes.",
	logic.PackageID + "/" + logic.IfFunctionID:  "Choose between two edges.",
	system.ForEachFullFunctionID:                "Run the nodes after its edge each for every item of a list.",
	system.SleepFullFunctionID:                  "Wait some time before the next node.",
}

// WorkflowSteps returns the functions that any workflow written by an agent may use.
func (a *AgentToolRegistry) WorkflowSteps() []ai.ToolDescriptor {
	pkgs, err := a.registry.List()
	if err != nil {
		return nil
	}
	var steps []ai.ToolDescriptor
	for _, pkg := range pkgs {
		for fullID, fn := range pkg.Functions {
			description, isFlow := flowSteps[fullID]
			if !isFlow && (!isDataTool(fullID) || !isExposableTool(fullID, fn)) {
				continue
			}
			if fn == nil || fn.Metadata == nil {
				continue
			}
			params := make([]workflow.ParameterSchema, 0, len(fn.Metadata.Input.Parameters))
			for name, p := range fn.Metadata.Input.Parameters {
				if !slices.Contains(hiddenInputs(fullID), name) {
					params = append(params, p)
				}
			}
			steps = append(steps, withOutputs(ai.ToolDescriptor{
				FunctionID:  fullID,
				Description: description,
				Parameters:  ai.ParameterSchemaToJSONSchema(params),
				OpenInputs:  fn.Metadata.Input.CustomParameters,
			}, fn))
		}
	}
	return steps
}

// withOutputs adds what a function returns, and the edges it chooses between.
func withOutputs(d ai.ToolDescriptor, fn *LoadedFunction) ai.ToolDescriptor {
	params := make([]workflow.ParameterSchema, 0, len(fn.Metadata.Output.Parameters))
	for name, p := range fn.Metadata.Output.Parameters {
		p.Name = cmp.Or(p.Name, name)
		params = append(params, p)
	}
	d.Outputs, _ = ai.ParameterSchemaToJSONSchema(params)["properties"].(map[string]any)
	for name, edge := range fn.Metadata.Output.Edges {
		d.Branches = append(d.Branches, ai.WorkflowBranch{Name: cmp.Or(edge.Name, name), Value: edge.ConditionalEdge.Value})
	}
	slices.SortFunc(d.Branches, func(a, b ai.WorkflowBranch) int { return cmp.Compare(a.Name, b.Name) })
	return d
}

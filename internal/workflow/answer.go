package workflow

import "github.com/open-source-cloud/fuse/pkg/store"

// Answer picks what a finished workflow says to the agent that asked it (ADR-0073): the output its
// a2a block names, or else that of the nodes with nothing after them. Of an agent node only its
// answer counts, not the steps it took.
func (f *GraphSchema) Answer(outputs map[string]any) any {
	if f.A2A != nil && f.A2A.Output != "" {
		values := store.New()
		for node, output := range outputs {
			values.Set(node, output)
		}
		return values.Get(f.A2A.Output)
	}
	hasNext := make(map[string]bool, len(f.Edges))
	for _, edge := range f.Edges {
		if !edge.OnError {
			hasNext[edge.From] = true
		}
	}
	isAgent := f.agentNodes()
	answers := make(map[string]any)
	var last any
	for _, node := range f.Nodes {
		output, ran := outputs[node.ID]
		if !ran || output == nil || hasNext[node.ID] {
			continue
		}
		if fields, ok := output.(map[string]any); ok && isAgent[node.ID] {
			output = fields["output"]
		}
		answers[node.ID], last = output, output
	}
	if len(answers) == 1 {
		return last
	}
	return answers
}

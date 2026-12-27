package ai

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
)

// Tools an agent finds when it needs them (ADR-0115). With toolSearch the model reads one tool that looks
// for the others, and a function is shown to it from the turn after it was found.

const (
	toolFind = "tool_find"
	// maxFoundTools caps the tools one search adds to what the model reads on every later turn.
	maxFoundTools = 8
	// foundInName is what a word counts for in the name of a function. Elsewhere it counts for 1.
	foundInName = 4
	// foundTools is the field of the answer that names the tools.
	foundTools = "tools"
)

var errNoToolQuery = errors.New("query is required: some words about what you want to do")

// searchableTools returns what an agent with toolSearch may find: what its node allows or, without a list,
// every function that can be a tool.
func searchableTools(descriptors []ToolDescriptor, allowed map[string]struct{}) []ToolDescriptor {
	return slices.DeleteFunc(slices.Clone(descriptors), func(d ToolDescriptor) bool {
		if allowed == nil {
			// Nobody would know that the agent waits for an event, so its node has to name this one.
			return d.FunctionID == system.WaitFullFunctionID
		}
		_, ok := allowed[d.FunctionID]
		return !ok
	})
}

// hideFunctions offers functions that the model has to find first.
func (e *agentExecutor) hideFunctions(descriptors []ToolDescriptor) {
	for _, d := range descriptors {
		e.addFunctionTool(d).hidden = true
	}
}

// addToolSearch offers tool_find when there is something to find.
func (e *agentExecutor) addToolSearch() {
	groups := e.toolGroups()
	if groups == "" {
		return
	}
	e.offered = append(e.offered, &agentTool{
		name: toolFind, id: toolFind, repeatable: true, trace: e.trace, saved: e.saved,
		description: "Find tools for what you want to do. You have many more tools than the ones you see, and you can call the ones this finds from your next turn on. " +
			"Look here before you say that you cannot do something. Search again with other words if nothing fits. " +
			"The groups, with how many tools each one has: " + groups + ".",
		parameters: toolSchema(map[string]any{
			"query": map[string]any{"type": "string", "description": "A few English words about the task, or the name of a group, such as: read pdf"},
		}, []string{"query"}),
		call: func(_ context.Context, _ string, args map[string]any) toolOutcome {
			query, _ := args["query"].(string)
			words := searchWords(query)
			if len(words) == 0 {
				return toolOutcome{err: errNoToolQuery.Error()}
			}
			return toolOutcome{data: e.findTools(words)}
		},
	})
}

// toolGroups lists the packages and accounts of the hidden tools, such as "fuse/pkg/pdf (6)".
func (e *agentExecutor) toolGroups() string {
	count := map[string]int{}
	for _, t := range e.offered {
		if t.hidden {
			count[t.groupOf()]++
		}
	}
	groups := make([]string, 0, len(count))
	for _, group := range slices.Sorted(maps.Keys(count)) {
		groups = append(groups, fmt.Sprintf("%s (%d)", group, count[group]))
	}
	return strings.Join(groups, ", ")
}

// findTools returns the hidden tools that fit the words best.
func (e *agentExecutor) findTools(words []string) map[string]any {
	type match struct {
		tool  *agentTool
		score int
	}
	var matches []match
	for _, t := range e.offered {
		if !t.hidden {
			continue
		}
		if score := t.fits(words); score > 0 {
			matches = append(matches, match{t, score})
		}
	}
	slices.SortFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.tool.name, b.tool.name))
	})
	found := make([]any, 0, maxFoundTools)
	for _, m := range matches[:min(len(matches), maxFoundTools)] {
		found = append(found, map[string]any{"name": m.tool.name, "description": m.tool.description})
	}
	result := map[string]any{foundTools: found}
	if left := len(matches) - len(found); left > 0 {
		result["moreThatFit"] = left
	}
	return result
}

// fits counts how well a tool fits the words: the ones of its name first, then the ones of what it takes
// and returns.
func (t *agentTool) fits(words []string) int {
	name := searchWords(t.function.FunctionID + " " + t.name)
	about := searchWords(t.description)
	inputs, _ := t.parameters["properties"].(map[string]any)
	for _, fields := range []map[string]any{inputs, t.function.Outputs} {
		for field, schema := range fields {
			about = append(about, searchWords(field)...)
			if s, ok := schema.(map[string]any); ok {
				text, _ := s["description"].(string)
				about = append(about, searchWords(text)...)
			}
		}
	}
	score := 0
	for _, word := range words {
		switch {
		case slices.ContainsFunc(name, sameWord(word)):
			score += foundInName
		case slices.ContainsFunc(about, sameWord(word)):
			score++
		}
	}
	return score
}

// commonWords say nothing about a tool, or are in the name of every function.
var commonWords = []string{"a", "an", "and", "by", "for", "from", "function", "fuse", "in", "into", "is", "of", "on", "or", "pkg", "the", "to", "tool", "with"}

// searchWords splits a text into lower case words, also at the capitals of a name such as dueDate.
func searchWords(text string) []string {
	var b strings.Builder
	var last rune
	for _, r := range text {
		if unicode.IsUpper(r) && unicode.IsLower(last) {
			b.WriteRune(' ')
		}
		b.WriteRune(unicode.ToLower(r))
		last = r
	}
	words := strings.FieldsFunc(b.String(), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return slices.DeleteFunc(words, func(word string) bool { return slices.Contains(commonWords, word) })
}

// sameWord compares words without a plural, and takes the start of a word of three letters or more.
func sameWord(wanted string) func(string) bool {
	wanted = singular(wanted)
	return func(word string) bool {
		word = singular(word)
		return word == wanted || (len(wanted) >= 3 && strings.HasPrefix(word, wanted))
	}
}

func singular(word string) string {
	if len(word) > 3 {
		return strings.TrimSuffix(word, "s")
	}
	return word
}

// hideTools takes the tools that the model did not find yet out of a request. What it found is read from the
// turns of the run, so it is the same after a restart. The tools stay callable, because the model may know
// one from an earlier message of its conversation.
func (e *agentExecutor) hideTools(_ agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
	if e.findTool(toolFind) == nil || req.Config == nil {
		return nil, nil
	}
	known := knownTools(req.Contents)
	for _, group := range req.Config.Tools {
		if group == nil {
			continue
		}
		group.FunctionDeclarations = slices.DeleteFunc(group.FunctionDeclarations, func(d *genai.FunctionDeclaration) bool {
			t := e.findTool(d.Name)
			return t != nil && t.hidden && !known[d.Name]
		})
	}
	return nil, nil
}

// knownTools returns the names of the tools that searches found or that the model called.
func knownTools(contents []*genai.Content) map[string]bool {
	known := map[string]bool{}
	for _, content := range contents {
		for _, part := range content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				known[part.FunctionCall.Name] = true
			}
			if part.FunctionResponse == nil || part.FunctionResponse.Name != toolFind {
				continue
			}
			found, _ := part.FunctionResponse.Response[foundTools].([]any)
			for _, item := range found {
				if tool, ok := item.(map[string]any); ok {
					name, _ := tool["name"].(string)
					known[name] = true
				}
			}
		}
	}
	return known
}

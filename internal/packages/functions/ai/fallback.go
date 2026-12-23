package ai

import (
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// maxFallbackModels caps the models one node may fall back to.
const maxFallbackModels = 5

// modelChoice names a model of a provider; empty values mean the configured defaults.
type modelChoice struct {
	provider string
	model    string
}

// modelChoices returns the models a node may use, in order: the one it names, then fallbackModels.
func modelChoices(input *workflow.FunctionInput) ([]modelChoice, error) {
	first := modelChoice{provider: input.GetStr("provider"), model: input.GetStr("model")}
	choices := []modelChoice{first}
	raw := input.Get("fallbackModels")
	if raw == nil {
		return choices, nil
	}
	list := input.GetAnySliceOrDefault("fallbackModels", nil)
	if names, ok := raw.([]string); ok {
		list = make([]any, 0, len(names))
		for _, name := range names {
			list = append(list, name)
		}
	}
	if list == nil || len(list) > maxFallbackModels {
		return nil, fmt.Errorf("fallbackModels must be a list of at most %d models", maxFallbackModels)
	}
	for i, item := range list {
		choice, err := parseModelChoice(item, first.provider)
		if err != nil {
			return nil, fmt.Errorf("fallbackModels[%d]: %w", i, err)
		}
		choices = append(choices, choice)
	}
	return choices, nil
}

// parseModelChoice reads a model id, or {provider, model}. A bare id is a model of nodeProvider.
func parseModelChoice(item any, nodeProvider string) (modelChoice, error) {
	choice := modelChoice{provider: nodeProvider}
	switch v := item.(type) {
	case string:
		choice.model = strings.TrimSpace(v)
	case map[string]any:
		if p, ok := v["provider"].(string); ok && p != "" {
			choice.provider = p
		}
		choice.model, _ = v["model"].(string)
		if choice.model == "" && choice.provider != nodeProvider {
			return choice, nil // The other provider's default model.
		}
	}
	if choice.model == "" {
		return modelChoice{}, errors.New("must be a model id or an object with provider and model")
	}
	return choice, nil
}

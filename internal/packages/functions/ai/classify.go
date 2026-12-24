package ai

import (
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ClassifyFunctionID is the id of the classification function.
const ClassifyFunctionID = "classify"

const classifySystemPrompt = "Classify the input into exactly one of the allowed labels. Return a confidence score from 0 to 1."

// ErrClassifyInputRequired is returned when required classification input is missing.
var ErrClassifyInputRequired = errors.New("ai/classify: input and classes are required")

var errClassesShape = errors.New("ai/classify: classes must be an array of strings or of {label, description} objects")

// ClassifyFunctionMetadata returns the metadata for the ai/classify function.
func ClassifyFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{Name: "input", Type: "string", Required: true, Description: "Text to classify"},
				{Name: "classes", Type: "array", Required: true, Description: "Allowed classes: a list of labels, or of {label, description} to tell the model what each one covers"},
				{Name: "instructions", Type: "string", Required: false, Description: "Extra rules for the model"},
				{Name: "minConfidence", Type: "float", Required: false, Description: "Confidence from 0 to 1 below which the classification is not accepted"},
				{Name: "fallbackLabel", Type: "string", Required: false, Description: "Label to return when the classification is not accepted, for example 'review'. Without it the model's label is returned with accepted false"},
				{Name: "provider", Type: "string", Required: false, Description: "Provider registry key. Defaults to the configured default provider"},
				{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
				{Name: "temperature", Type: "float", Required: false, Description: "Sampling temperature (0 is usual for classification); if omitted the provider default is used"},
				fallbackModelsParameter(),
				{Name: "decisionModels", Type: "array", Required: false, Description: "Use decision models, tried in order, instead of a chat model: the confidence is then the probability the model gave the label. Needs the openrouter provider, for example ['typesafe/jev-1.16']"},
				decisionParameters()[0],
			},
			Edges: workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "output", Type: "map", Required: true, Description: "{label, confidence, accepted}. suggestedLabel is the model's label when fallbackLabel replaced it; probabilities by label come from decision models"},
				{Name: "model", Type: "string", Required: true, Description: "The model that answered"},
				{Name: "usage", Type: "map", Required: false, Description: "Token usage: promptTokens, completionTokens, totalTokens, cachedTokens"},
			},
			Edges:                  []workflow.OutputEdgeMetadata{},
			ConditionalOutput:      true,
			ConditionalOutputField: "output.label",
		},
	}
}

// class is one label a text may get.
type class struct {
	label       string
	description string
}

// classification is what a classify node asks for.
type classification struct {
	text          string
	classes       []class
	instructions  string
	minConfidence float64
	fallbackLabel string
}

func makeClassifyFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		c, err := parseClassification(input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		models, err := decisionModels(input, "decisionModels")
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/classify: %w", err))
		}
		if len(models) > 0 {
			return runDecision(execInfo, providers, usage, c.decisionCall(models))
		}
		return runDataFunction(execInfo, providers, usage, c.structuredCall(optionalTemperature(input)))
	}
}

func parseClassification(input *workflow.FunctionInput) (classification, error) {
	c := classification{
		text:          input.GetStr("input"),
		instructions:  strings.TrimSpace(input.GetStr("instructions")),
		fallbackLabel: strings.TrimSpace(input.GetStr("fallbackLabel")),
	}
	classes, err := parseClasses(input.Get("classes"))
	if err != nil {
		return c, err
	}
	if strings.TrimSpace(c.text) == "" || len(classes) == 0 {
		return c, ErrClassifyInputRequired
	}
	c.classes = classes
	if raw := input.Get("minConfidence"); raw != nil {
		minimum, ok := toFloat(raw)
		if !ok || minimum < 0 || minimum > 1 {
			return c, errors.New("ai/classify: minConfidence must be a number from 0 to 1")
		}
		c.minConfidence = minimum
	}
	return c, nil
}

func (c classification) labels() []string {
	labels := make([]string, 0, len(c.classes))
	for _, class := range c.classes {
		labels = append(labels, class.label)
	}
	return labels
}

// structuredCall asks a chat model, which states its own confidence.
func (c classification) structuredCall(temperature *float32) structuredCall {
	lines := make([]string, 0, len(c.classes))
	for _, class := range c.classes {
		line := class.label
		if class.description != "" {
			line += ": " + class.description
		}
		lines = append(lines, line)
	}
	system := classifySystemPrompt
	if c.instructions != "" {
		system += "\n\nAdditional instructions:\n" + c.instructions
	}
	label := field{Enum: c.labels()}
	label.ParameterSchema = workflow.ParameterSchema{Name: "label", Type: "string", Required: true, Description: "One of the allowed class labels"}
	confidence := field{ParameterSchema: workflow.ParameterSchema{Name: "confidence", Type: "float", Required: true, Description: "Confidence from 0 to 1"}}
	return structuredCall{
		Function:    ClassifyFunctionID,
		Temperature: temperature,
		System:      system,
		Contents:    userTurn(fmt.Sprintf("Allowed labels, one per line:\n%s\n\nInput:\n%s", strings.Join(lines, "\n"), c.text)),
		Schema:      []field{label, confidence},
		Check:       c.accept,
	}
}

// decisionCall asks decision models, which give a probability to every label.
func (c classification) decisionCall(models []string) decisionCall {
	criteria := make(map[string]string, len(c.classes))
	for _, class := range c.classes {
		criteria[class.label] = class.label
		if class.description != "" {
			criteria[class.label] = class.description
		}
	}
	instructions := "Which class does the input belong to?"
	if c.instructions != "" {
		instructions += "\n" + c.instructions
	}
	return decisionCall{
		function:  ClassifyFunctionID,
		models:    models,
		state:     c.text,
		questions: map[string]llm.Question{"class": {Type: llm.QuestionChoice, Instructions: instructions, Criteria: criteria}},
		output: func(answers map[string]llm.Answer) (map[string]any, error) {
			q := question{kind: questionChoice, labels: c.labels()}
			label, probability, ok := q.pick(answers["class"])
			if !ok {
				return nil, errors.New("the model did not pick a class")
			}
			out := map[string]any{"label": label, "confidence": probability, "probabilities": answers["class"].Probabilities}
			return out, c.accept(out)
		},
	}
}

// accept checks the confidence of a model's answer and applies minConfidence.
func (c classification) accept(obj map[string]any) error {
	confidence, ok := obj["confidence"].(float64)
	if !ok || confidence < 0 || confidence > 1 {
		return errors.New("model returned confidence outside [0, 1]")
	}
	obj["accepted"] = confidence >= c.minConfidence
	if obj["accepted"] == false && c.fallbackLabel != "" {
		obj["label"], obj["suggestedLabel"] = c.fallbackLabel, obj["label"]
	}
	return nil
}

// parseClasses reads the classes input: labels, or {label, description} objects.
func parseClasses(raw any) ([]class, error) {
	var classes []class
	if labels, ok := stringSlice(raw); ok {
		for _, label := range labels {
			classes = append(classes, class{label: label})
		}
	} else if list, ok := raw.([]any); ok {
		for _, item := range list {
			c, err := parseClass(item)
			if err != nil {
				return nil, err
			}
			classes = append(classes, c)
		}
	} else if raw != nil {
		return nil, errClassesShape
	}
	return normalizeClasses(classes)
}

func parseClass(item any) (class, error) {
	switch v := item.(type) {
	case string:
		return class{label: v}, nil
	case map[string]any:
		label, isText := v["label"].(string)
		if !isText {
			return class{}, errClassesShape
		}
		description, _ := v["description"].(string)
		return class{label: label, description: strings.TrimSpace(description)}, nil
	default:
		return class{}, errClassesShape
	}
}

func stringSlice(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return values, true
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if label, ok := value.(string); ok {
				result = append(result, label)
			} else {
				return nil, false
			}
		}
		return result, true
	default:
		return nil, false
	}
}

// normalizeClasses trims the labels and rejects ones that could not be told apart.
func normalizeClasses(classes []class) ([]class, error) {
	seen := make([]string, 0, len(classes))
	for i := range classes {
		label := strings.TrimSpace(classes[i].label)
		if label == "" || strings.ContainsAny(label, "\r\n") {
			return nil, errors.New("ai/classify: classes must not contain empty or multi-line labels")
		}
		if _, found := matchClass(seen, label); found {
			return nil, fmt.Errorf("ai/classify: duplicate class %q (matching ignores case)", label)
		}
		seen = append(seen, label)
		classes[i].label = label
	}
	return classes, nil
}

// matchClass returns the configured spelling of label, ignoring case and surrounding space.
func matchClass(classes []string, label string) (string, bool) {
	label = strings.TrimSpace(label)
	for _, class := range classes {
		if strings.EqualFold(class, label) {
			return class, true
		}
	}
	return "", false
}

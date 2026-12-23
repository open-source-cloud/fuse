package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// respondToolName is the synthetic tool the model is forced to call to deliver structured output.
const respondToolName = "respond"

// structuredRepairAttempts bounds how many times runStructured asks the model.
const structuredRepairAttempts = 2

// parseOutputSchema reads the optional `outputSchema` input (a list of ParameterSchema-shaped
// objects) into typed schema params. Absent/invalid returns nil (free-form output).
func parseOutputSchema(input *workflow.FunctionInput) []workflow.ParameterSchema {
	raw := input.GetAnySliceOrDefault("outputSchema", nil)
	if len(raw) == 0 {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var schema []workflow.ParameterSchema
	if json.Unmarshal(b, &schema) != nil {
		return nil
	}
	return schema
}

// structuredCall describes one structured-output request (ADR-0030).
type structuredCall struct {
	// Function is the function id used for usage metrics and error messages.
	Function string
	// Model is the model id the node asked for; empty means the provider's default.
	Model       string
	Temperature *float32
	// System is the system prompt.
	System   string
	Contents []*genai.Content
	Schema   []workflow.ParameterSchema
	// Check runs after the schema check. An error from it is treated like a schema error: the
	// model is asked again with the reason, so domain rules (an allowed label, a value range)
	// get the same repair attempt as a missing field.
	Check func(map[string]any) error
	// Enum lists allowed values advertised to the model, by field name.
	Enum map[string][]string
}

// respondConfig builds a request config that offers one tool, "respond", whose parameters are the
// JSON Schema of the output, and forces the model to call it. This path works on every provider,
// because all of them support tool calling.
func (c structuredCall) respondConfig() *genai.GenerateContentConfig {
	schema := ParameterSchemaToJSONSchema(c.Schema)
	properties, _ := schema["properties"].(map[string]any)
	for field, values := range c.Enum {
		if property, ok := properties[field].(map[string]any); ok {
			property["enum"] = values
		}
	}
	return &genai.GenerateContentConfig{
		SystemInstruction: systemInstruction(c.System),
		Temperature:       c.Temperature,
		Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
			Name:                 respondToolName,
			Description:          "Return the final answer as JSON arguments matching the required schema.",
			ParametersJsonSchema: schema,
		}}}},
		ToolConfig: &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAny}},
	}
}

// parse reads and validates the object of a model turn.
func (c structuredCall) parse(turn *genai.Content) (map[string]any, error) {
	obj, err := parseRespond(turn)
	if err != nil {
		return nil, err
	}
	if err := validateAgainstSchema(obj, c.Schema); err != nil {
		return nil, err
	}
	if c.Check != nil {
		if err := c.Check(obj); err != nil {
			return nil, err
		}
	}
	return obj, nil
}

// runStructured coerces a completion into a typed object (ADR-0030): it forces the respond tool,
// validates the arguments and, when they do not fit, asks again up to structuredRepairAttempts times.
func runStructured(ctx context.Context, m *meteredModel, call structuredCall) (map[string]any, error) {
	contents := call.Contents
	var lastErr error
	for range structuredRepairAttempts {
		turn, err := m.complete(ctx, contents, call.respondConfig())
		// Arguments that are not JSON are the model's mistake, like a missing field.
		if err != nil && !errors.Is(err, openaimodel.ErrFunctionCallArgs) {
			return nil, fmt.Errorf("structured output call failed: %w", err)
		}
		if err == nil {
			var obj map[string]any
			if obj, err = call.parse(turn); err == nil {
				return obj, nil
			}
		}
		lastErr = err
		// Repair: ask again from the original turns plus a note, so no tool call is left unanswered.
		contents = appendTurn(call.Contents, fmt.Sprintf("The previous response was not valid (%v). Call the %q tool again with arguments that match the schema.", lastErr, respondToolName))
	}
	return nil, fmt.Errorf("structured output did not match the schema after %d attempts: %w", structuredRepairAttempts, lastErr)
}

// appendTurn returns contents followed by a user message, leaving contents untouched.
func appendTurn(contents []*genai.Content, text string) []*genai.Content {
	return append(slices.Clone(contents), genai.NewContentFromText(text, genai.RoleUser))
}

// parseRespond extracts the structured object from a model turn: the arguments of the respond tool
// call, or the text of the turn when it is a JSON object.
func parseRespond(turn *genai.Content) (map[string]any, error) {
	calls := functionCalls(turn)
	for _, call := range calls {
		if call.Name == respondToolName || len(calls) == 1 {
			return call.Args, nil
		}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(contentText(turn)), &obj); err == nil && obj != nil {
		return obj, nil
	}
	return nil, errors.New("model did not return structured output")
}

// validateAgainstSchema checks required fields are present and that present fields are of a
// compatible JSON type. It is intentionally lenient (a guard, not a full JSON-Schema validator).
func validateAgainstSchema(obj map[string]any, schema []workflow.ParameterSchema) error {
	for _, p := range schema {
		v, ok := obj[p.Name]
		if !ok || (v == nil && !p.Required) {
			// An optional field the model could not fill may come back as null.
			if !ok && p.Required {
				return fmt.Errorf("missing required field %q", p.Name)
			}
			continue
		}
		if !valueMatchesType(v, p.Type) {
			return fmt.Errorf("field %q has wrong type (want %s)", p.Name, p.Type)
		}
	}
	return nil
}

// valueMatchesType reports whether a JSON-decoded value is compatible with a FUSE schema type.
func valueMatchesType(v any, t string) bool {
	switch t {
	case "", "any":
		return true
	case "string":
		_, ok := v.(string)
		return ok
	case "bool":
		_, ok := v.(bool)
		return ok
	case "int", "float":
		_, ok := v.(float64) // JSON numbers decode to float64
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "map", "object":
		_, ok := v.(map[string]any)
		return ok
	default:
		return true
	}
}

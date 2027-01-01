package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/packages/files"
)

// respondToolName is the synthetic tool the model is forced to call to deliver structured output.
const respondToolName = "respond"

// structuredRepairAttempts bounds how many times runStructured asks the model.
const structuredRepairAttempts = 2

// structuredCall describes one structured-output request (ADR-0030).
type structuredCall struct {
	// Function is the function id used for usage metrics and error messages.
	Function    string
	Temperature *float32
	// System is the system prompt.
	System   string
	Contents []*genai.Content
	// Images are keys of Files that go before the text of the last turn.
	Images []string
	Files  *files.Store
	Schema []field
	// JSONSchema describes the output instead of Schema when the workflow gives a JSON Schema.
	JSONSchema *outputJSONSchema
	// Check runs after the schema check. An error from it is treated like a schema error: the
	// model is asked again with the reason, so domain rules (an allowed label, a value range)
	// get the same repair attempt as a missing field.
	Check func(map[string]any) error
}

// respondConfig builds a request config that offers one tool, "respond", whose parameters are the
// JSON Schema of the output, and forces the model to call it. This path works on every provider,
// because all of them support tool calling.
func (c structuredCall) respondConfig() *genai.GenerateContentConfig {
	return &genai.GenerateContentConfig{
		SystemInstruction: systemInstruction(c.System),
		Temperature:       c.Temperature,
		Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
			Name:                 respondToolName,
			Description:          "Return the final answer as JSON arguments matching the required schema.",
			ParametersJsonSchema: c.parameters(),
		}}}},
		ToolConfig: &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAny}},
	}
}

// schemaConfig builds a request config that asks for JSON text with the schema, for backends that can
// hold a model to it.
func (c structuredCall) schemaConfig() *genai.GenerateContentConfig {
	return &genai.GenerateContentConfig{
		SystemInstruction:  systemInstruction(c.System),
		Temperature:        c.Temperature,
		ResponseMIMEType:   "application/json",
		ResponseJsonSchema: c.parameters(),
	}
}

// parameters returns the JSON Schema of the answer.
func (c structuredCall) parameters() map[string]any {
	if c.JSONSchema != nil {
		return c.JSONSchema.raw
	}
	return fieldsToJSONSchema(c.Schema)
}

// validate checks an answer against the schema the model was given.
func (c structuredCall) validate(obj map[string]any) error {
	if c.JSONSchema != nil {
		return c.JSONSchema.validate(obj)
	}
	return validateFields(obj, c.Schema, "")
}

// clean drops the nulls models write in fields they left empty. A JSON Schema says itself where a
// null is allowed, so its answers stay as they are.
func (c structuredCall) clean(obj map[string]any) any {
	if c.JSONSchema != nil {
		return obj
	}
	return dropNulls(obj)
}

// parse reads and validates the object of a model turn.
func (c structuredCall) parse(turn *genai.Content) (map[string]any, error) {
	obj, err := parseRespond(turn)
	if err != nil {
		return nil, err
	}
	if err := c.validate(obj); err != nil {
		return nil, err
	}
	if c.Check != nil {
		if err := c.Check(obj); err != nil {
			return nil, err
		}
	}
	return obj, nil
}

// runStructured coerces a completion into a typed object (ADR-0030): it forces the respond tool, or
// asks for JSON where the provider is set to it, validates the answer and, when they do not fit, asks again up to structuredRepairAttempts times.
func runStructured(ctx context.Context, m *meteredModel, call structuredCall) (map[string]any, error) {
	config, repair := call.respondConfig(), fmt.Sprintf("Call the %q tool again with arguments that match the schema.", respondToolName)
	if m.jsonSchema {
		config, repair = call.schemaConfig(), "Answer again with JSON that matches the schema."
	}
	contents := call.Contents
	var lastErr error
	for range structuredRepairAttempts {
		turn, err := m.complete(ctx, contents, config)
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
		contents = appendTurn(call.Contents, fmt.Sprintf("The previous response was not valid (%v). %s", lastErr, repair))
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

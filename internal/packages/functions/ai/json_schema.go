package ai

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

// errJSONSchemaInvalid is wrapped by parseObjectSchema when a JSON Schema cannot be used.
var errJSONSchemaInvalid = errors.New("invalid JSON Schema")

// outputJSONSchema is a JSON Schema given by the workflow: the raw form sent to the model and the
// resolved form that checks its answer.
type outputJSONSchema struct {
	raw      map[string]any
	resolved *jsonschema.Resolved
}

// parseObjectSchema reads a JSON Schema whose root is an object, because a tool call's arguments
// are always one. Remote references are not loaded: the engine never fetches a URL for a schema.
func parseObjectSchema(v any) (*outputJSONSchema, error) {
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: want an object, got %T", errJSONSchemaInvalid, v)
	}
	if raw["type"] != jsonTypeObject {
		return nil, fmt.Errorf("%w: the root must have \"type\": \"object\"", errJSONSchemaInvalid)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJSONSchemaInvalid, err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(b, &schema); err != nil {
		return nil, fmt.Errorf("%w: %w", errJSONSchemaInvalid, err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJSONSchemaInvalid, err)
	}
	return &outputJSONSchema{raw: raw, resolved: resolved}, nil
}

func (s *outputJSONSchema) validate(obj map[string]any) error {
	return s.resolved.Validate(obj)
}

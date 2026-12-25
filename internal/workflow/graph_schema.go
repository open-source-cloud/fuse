package workflow

import (
	"encoding/json"
	"errors"
	"maps"

	"github.com/go-playground/validator/v10"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrGraphIDIsEmpty return when ID is empty
	ErrGraphIDIsEmpty = errors.New("ID is empty")
	// ErrNullGraphSchema is returned when the JSON of a schema is null instead of an object
	ErrNullGraphSchema = errors.New("a workflow schema must be a JSON object, not null")
)

// GraphSchema represents a data structure containing nodes and edges, identified by a unique ID and optionally named.
type GraphSchema struct {
	ID       string            `json:"id" validate:"required"`
	Name     string            `json:"name" validate:"required,lte=100"`
	Nodes    []*NodeSchema     `json:"nodes" validate:"required,dive,required"`
	Edges    []*EdgeSchema     `json:"edges" validate:"required,dive,required"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Tags     map[string]string `json:"tags,omitempty"`
	// RunMetadata names what each run keeps so that lists of runs can be filtered by it. A value is a
	// text where {{input.FIELD}} stands for a field of the trigger input (ADR-0098)
	RunMetadata   map[string]string              `json:"runMetadata,omitempty"`
	Timeout       *GraphTimeoutConfig            `json:"timeout,omitempty"`
	Concurrency   *pkgworkflow.ConcurrencyConfig `json:"concurrency,omitempty"`
	Debounce      *DebounceConfig                `json:"debounce,omitempty"`
	SpendLimit    *pkgworkflow.SpendLimitConfig  `json:"spendLimit,omitempty"`
	TriggerConfig *TriggerConfig                 `json:"triggerConfig,omitempty"`
	OnFailure     *OnFailureConfig               `json:"onFailure,omitempty"`
	OnEnd         *OnEndConfig                   `json:"onEnd,omitempty"`
	// A2A publishes the workflow as an agent (ADR-0063)
	A2A *A2AConfig `json:"a2a,omitempty"`
	// Input is what the trigger input must look like, whatever starts the workflow (ADR-0082)
	Input *DataContract `json:"input,omitempty"`
	// Output is what the result of the workflow is and must look like (ADR-0082)
	Output *OutputContract `json:"output,omitempty"`
	// Chat lets people and apps talk to the agents of the workflow (ADR-0072)
	Chat *ChatConfig `json:"chat,omitempty"`
}

// schemaValidator is shared because it keeps what it learned about each type. A new one reads the tags
// of every struct again, and a schema is validated several times for each execution.
var schemaValidator = validator.New(validator.WithRequiredStructEnabled())

// NewGraphSchemaFromJSON creates a new graph schema from a JSON specification
func NewGraphSchemaFromJSON(jsonSpec []byte) (*GraphSchema, error) {
	var schema *GraphSchema
	err := json.Unmarshal(jsonSpec, &schema)
	if err != nil {
		return nil, err
	}
	if schema == nil {
		return nil, ErrNullGraphSchema
	}
	return schema, nil
}

// Validate validates the graph schema
func (f *GraphSchema) Validate() error {
	if err := schemaValidator.Struct(f); err != nil {
		return err
	}
	if f.OnFailure != nil {
		if err := ValidateFailureNotify(f.OnFailure.Notify); err != nil {
			return err
		}
	}
	if f.OnEnd != nil {
		return ValidateRunEndNotify(f.OnEnd.Notify)
	}
	return nil
}

// Clone clones the graph schema and returns a new instance
func (f *GraphSchema) Clone() GraphSchema {
	nodes := make([]*NodeSchema, len(f.Nodes))
	edges := make([]*EdgeSchema, len(f.Edges))

	for i, node := range f.Nodes {
		nodes[i] = node.Clone()
	}

	for i, edge := range f.Edges {
		edges[i] = edge.Clone()
	}

	clone := GraphSchema{
		ID:          f.ID,
		Name:        f.Name,
		Nodes:       nodes,
		Edges:       edges,
		Metadata:    maps.Clone(f.Metadata),
		Tags:        maps.Clone(f.Tags),
		RunMetadata: maps.Clone(f.RunMetadata),
		Timeout:     f.Timeout,
		OnFailure:   f.OnFailure.clone(),
		OnEnd:       f.OnEnd.clone(),
		A2A:         f.A2A.Clone(),
		Input:       f.Input.clone(),
		Output:      f.Output.clone(),
		Chat:        f.Chat.Clone(),
	}
	if f.Concurrency != nil {
		cc := *f.Concurrency
		clone.Concurrency = &cc
	}
	if f.Debounce != nil {
		d := *f.Debounce
		clone.Debounce = &d
	}
	if f.SpendLimit != nil {
		sl := *f.SpendLimit
		clone.SpendLimit = &sl
	}
	if f.TriggerConfig != nil {
		tc := *f.TriggerConfig
		tc.Webhook = f.TriggerConfig.Webhook.cloneAPI()
		clone.TriggerConfig = &tc
	}
	return clone
}

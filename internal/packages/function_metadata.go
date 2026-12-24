package packages

import (
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// FunctionMetadata metadata for a registered function
	FunctionMetadata struct {
		Transport   transport.Type              `json:"transport"`
		Input       FunctionInputMetadata       `json:"input"`
		Output      FunctionOutputMetadata      `json:"output"`
		Concurrency *workflow.ConcurrencyConfig `json:"concurrency,omitempty"`
		RateLimit   *workflow.RateLimitConfig   `json:"rateLimit,omitempty"`
		// Repeatable functions may run twice with the same input (workflow.FunctionMetadata).
		Repeatable bool `json:"repeatable,omitempty"`
		// Resumable functions run again when a restart cut them off (workflow.FunctionMetadata).
		Resumable bool `json:"resumable,omitempty"`
	}

	// FunctionInputMetadata input metadata for a registered function
	FunctionInputMetadata struct {
		// CustomParameters serves to indicate that the some parameters are schemaless and can be mapped directly from the input (raw data).
		// This is useful for functions like (logic/if), (logic/switch), (logic/for).
		// For using the raw values as conditions of the function expressions.
		CustomParameters bool                                `json:"customParameters"`
		Parameters       map[string]workflow.ParameterSchema `json:"parameters"`
		Edges            FunctionInputEdgeMetadata           `json:"edges"`
	}

	// FunctionInputEdgeMetadata input's edge metadata for a registered function
	FunctionInputEdgeMetadata struct {
		Count      int                                 `json:"count"`
		Parameters map[string]workflow.ParameterSchema `json:"parameters"`
	}

	// FunctionOutputMetadata output metadata for a registered function
	FunctionOutputMetadata struct {
		Parameters             map[string]workflow.ParameterSchema   `json:"parameters"`
		ConditionalOutput      bool                                  `json:"conditionalOutput"`
		ConditionalOutputField string                                `json:"conditionalOutputField"`
		Edges                  map[string]FunctionOutputEdgeMetadata `json:"edges"`
	}

	// FunctionOutputEdgeMetadata output's edge metadata for a registered function
	FunctionOutputEdgeMetadata struct {
		Name            string                              `json:"name"`
		ConditionalEdge workflow.ConditionalEdgeMetadata    `json:"conditionalEdge"`
		Count           int                                 `json:"count"`
		Parameters      map[string]workflow.ParameterSchema `json:"parameters"`
	}
)

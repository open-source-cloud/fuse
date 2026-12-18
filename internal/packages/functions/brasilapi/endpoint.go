package brasilapi

import (
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Location says where a parameter goes in the request URL
type Location string

const (
	// InPath marks a parameter that fills a {name} segment of the endpoint path
	InPath Location = "path"
	// InQuery marks a parameter sent in the query string
	InQuery Location = "query"
)

// defaultTimeoutSeconds is used when the timeout input is not set
const defaultTimeoutSeconds = 10

// Param describes one input of a BrasilAPI endpoint
type Param struct {
	Name        string
	In          Location
	Type        string
	Required    bool
	Description string
	Validations []string
}

// Endpoint describes one BrasilAPI GET endpoint exposed as a workflow function
type Endpoint struct {
	// ID is the function id inside the package (full id: fuse/pkg/brasilapi/<ID>)
	ID string
	// Path is relative to the base URL, with {name} placeholders for path params
	Path string
	// Summary is a one-line description of what the endpoint returns
	Summary string
	Params  []Param
}

func pathParam(name, typ, description string, validations ...string) Param {
	return Param{Name: name, In: InPath, Type: typ, Required: true, Description: description, Validations: validations}
}

func queryParam(name, typ string, required bool, description string, validations ...string) Param {
	return Param{Name: name, In: InQuery, Type: typ, Required: required, Description: description, Validations: validations}
}

// Metadata returns the workflow function metadata for the endpoint
func (e Endpoint) Metadata() workflow.FunctionMetadata {
	params := make([]workflow.ParameterSchema, 0, len(e.Params)+1)
	for _, p := range e.Params {
		params = append(params, workflow.ParameterSchema{
			Name:        p.Name,
			Type:        p.Type,
			Required:    p.Required,
			Validations: p.Validations,
			Description: p.Description,
		})
	}
	params = append(params, workflow.ParameterSchema{
		Name:        "timeout",
		Type:        "int",
		Description: "Request timeout in seconds",
		Default:     defaultTimeoutSeconds,
	})

	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges: workflow.InputEdgeMetadata{
				Parameters: make([]workflow.ParameterSchema, 0),
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "data",
					Type:        "any",
					Required:    true,
					Description: "JSON response body decoded as an object or a list",
				},
				{
					Name:        "status",
					Type:        "int",
					Required:    true,
					Description: "HTTP status code returned by BrasilAPI",
				},
			},
			Edges: make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

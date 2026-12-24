package dtos

type (
	// GraphQLRequest is the body of POST and QUERY /v1/graphql.
	GraphQLRequest struct {
		Query         string         `json:"query" example:"{ products(where: {code: {startsWith: \"84\"}}) { rows { code } } }"`
		OperationName string         `json:"operationName,omitempty"`
		Variables     map[string]any `json:"variables,omitempty"`
		// Extensions is accepted, as the protocol asks, and not used.
		Extensions map[string]any `json:"extensions,omitempty"`
	}

	// GraphQLResponse is the answer to a GraphQL request.
	GraphQLResponse struct {
		Data   any            `json:"data,omitempty" swaggertype:"object"`
		Errors []GraphQLError `json:"errors,omitempty"`
	}

	// GraphQLError is one error of a GraphQL request.
	GraphQLError struct {
		Message    string         `json:"message"`
		Path       []any          `json:"path,omitempty" swaggertype:"array,string"`
		Extensions map[string]any `json:"extensions,omitempty"`
	}
)

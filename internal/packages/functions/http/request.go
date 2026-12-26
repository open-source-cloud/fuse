package http

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/http"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// HTTPFunctionID is the id of the request function
const HTTPFunctionID = "request"

var (
	// ErrURLRequired is the error returned when the url is required
	ErrURLRequired = errors.New("url is required")
	// ErrMethodRequired is the error returned when the method is required
	ErrMethodRequired = errors.New("method is required")
	// ErrMethodNotAllowed is the error returned when the method is not allowed
	ErrMethodNotAllowed = errors.New("method not allowed")
)

// RequestFunctionMetadata returns the metadata for the request function
func RequestFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "host",
					Type:        "string",
					Required:    true,
					Validations: nil,
					Description: "The host to request",
					Default:     "",
				},
				{
					Name:        "path",
					Type:        "string",
					Required:    true,
					Validations: nil,
					Description: "The path to request",
					Default:     "",
				},
				{
					Name:        "method",
					Type:        "string",
					Required:    true,
					Validations: []string{"in=GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS"},
					Description: "The HTTP method to use",
					Default:     "GET",
				},
				{
					Name:        "body",
					Type:        "string",
					Required:    false,
					Validations: nil,
					Description: "The body of the request",
					Default:     "",
				},
				{
					Name:        "headers",
					Type:        "map",
					Required:    false,
					Validations: nil,
					Description: "HTTP request headers as a map (JSON object)",
					Default:     nil,
				},
				{
					Name:        "timeout",
					Type:        "int",
					Required:    false,
					Validations: nil,
					Description: "The timeout of the request",
					Default:     10,
				},
				{
					Name:        "asText",
					Type:        "bool",
					Required:    false,
					Validations: nil,
					Description: "Return the body in the output text, in UTF-8, instead of in body. A binary answer fails the node",
					Default:     false,
				},
				transport.IdempotencyHeaderParameter(),
			},
			Edges: workflow.InputEdgeMetadata{
				Count:      0,
				Parameters: make([]workflow.ParameterSchema, 0),
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "body",
					Type:        "[]byte",
					Required:    false,
					Validations: nil,
					Description: "The raw body of the response. Empty with asText",
					Default:     nil,
				},
				{
					Name:        "status",
					Type:        "int",
					Required:    true,
					Validations: nil,
					Description: "The status of the response",
					Default:     200,
				},
				{
					Name:        "headers",
					Type:        "map[string]string",
					Required:    true,
					Validations: nil,
					Description: "The headers of the response",
					Default:     map[string]string{},
				},
				{
					Name:        "text",
					Type:        "string",
					Required:    false,
					Validations: nil,
					Description: "The body as text in UTF-8, only with asText",
					Default:     nil,
				},
				{
					Name:        "json",
					Type:        "any",
					Required:    false,
					Validations: nil,
					Description: "The parsed body when the response says it is JSON: an object, a list or a single value. An empty object when it is not JSON",
					Default:     nil,
				},
			},
			Edges: make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// RequestFunction executes the request function
func RequestFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input

	request, err := makeRequestSchema(input)
	if err != nil {
		log.Err(err).Msg("invalid HTTP request")
		return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{"error": err.Error()}), nil
	}

	request.Context = execInfo.Context()
	addStepKey(request, execInfo)

	host := input.GetStr("host")
	client := http.NewClient(host)

	response, err := client.SendRequest(request)
	if err != nil {
		err = withoutURL(err)
		log.Err(err).Str("method", request.Method).Msg("HTTP request failed")
		return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{"error": err.Error()}), nil
	}

	// if the response is a JSON response and the body is not empty, we need to unmarshal the body
	var jsonBody any = map[string]any{}
	if response.IsJSON() && len(response.Body) > 0 {
		var parsed any
		if err := json.Unmarshal(response.Body, &parsed); err != nil {
			log.Warn().Msg("the HTTP response is not the JSON it says it is")
		} else {
			jsonBody = parsed
		}
	}

	output := map[string]any{
		"status":  response.StatusCode,
		"headers": response.Headers,
		"json":    jsonBody,
	}
	if asText, _ := input.Get("asText").(bool); asText {
		text, err := decodeText(response.Body, response.Headers["Content-Type"])
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		output["text"] = text
	} else {
		output["body"] = response.Body
	}
	return workflow.NewFunctionResult(workflow.FunctionSuccess, output), nil
}

// addStepKey sends the key of the step with a request that would do its work again when repeated.
func addStepKey(request *http.Request, execInfo *workflow.ExecutionInfo) {
	name, ok := transport.StepKeyHeader(execInfo, request.Method, func(name string) bool {
		for header := range request.Headers {
			if strings.EqualFold(header, name) {
				return true
			}
		}
		return false
	})
	if !ok {
		return
	}
	headers := maps.Clone(request.Headers)
	if headers == nil {
		headers = map[string]string{}
	}
	headers[name] = execInfo.StepKey
	request.Headers = headers
}

// makeRequestSchema makes a request schema from the input
func makeRequestSchema(input *workflow.FunctionInput) (*http.Request, error) {
	request := &http.Request{}

	path := input.GetStr("path")
	if path == "" {
		return nil, ErrURLRequired
	}
	request.Path = path

	method := input.GetStr("method")
	if method == "" {
		return nil, ErrMethodRequired
	}
	request.Method = method

	body := input.GetStr("body")
	if body != "" {
		request.Body = body
	}

	headers := input.GetMapStr("headers")

	// if headers is not empty, we need to add it to the request
	if len(headers) > 0 {
		request.Headers = headers
	}

	timeout := input.GetInt("timeout")
	if timeout == 0 {
		timeout = 10
	}
	request.Timeout = time.Duration(timeout) * time.Second

	return request, nil
}

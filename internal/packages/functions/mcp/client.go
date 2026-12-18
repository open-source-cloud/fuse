package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	clientName            = "fuse"
	defaultTimeoutSeconds = 30
)

// ErrURLRequired is returned when the server url input is missing
var ErrURLRequired = errors.New("url is required")

// connectionParameters are the inputs shared by every mcp function. The url and token are
// expected to come from a credential ({{credential:ID.FIELD}}), never typed into the schema.
func connectionParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{
			Name:        "url",
			Type:        "string",
			Required:    true,
			Description: "Streamable HTTP endpoint of the MCP server, e.g. https://example.com/mcp",
		},
		{
			Name:        "token",
			Type:        "string",
			Required:    false,
			Description: "Bearer or OAuth access token sent as Authorization: Bearer <token>. Map it from a credential",
		},
		{
			Name:        "headers",
			Type:        "map",
			Required:    false,
			Description: "Extra HTTP headers sent on every request to the server",
		},
		{
			Name:        "timeout",
			Type:        "int",
			Required:    false,
			Description: "Timeout in seconds for connecting and running the call",
			Default:     defaultTimeoutSeconds,
		},
	}
}

// connection is the parsed connection input of a node
type connection struct {
	url     string
	token   string
	headers map[string]string
	timeout time.Duration
}

func connectionFrom(input *workflow.FunctionInput) (connection, error) {
	c := connection{
		url:     strings.TrimSpace(input.GetStr("url")),
		token:   input.GetStr("token"),
		headers: input.GetMapStr("headers"),
		timeout: time.Duration(input.GetInt("timeout")) * time.Second,
	}
	if c.url == "" {
		return c, ErrURLRequired
	}
	if c.timeout <= 0 {
		c.timeout = defaultTimeoutSeconds * time.Second
	}
	return c, nil
}

// headerTransport adds the auth and custom headers to every request the MCP client makes.
type headerTransport struct {
	base    http.RoundTripper
	token   string
	headers map[string]string
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.base.RoundTrip(req)
}

// withSession connects to the server, runs fn and closes the session. One session per call keeps
// the function stateless, so it behaves the same on every replica.
func withSession(c connection, fn func(ctx context.Context, cs *sdk.ClientSession) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	httpClient := &http.Client{Transport: &headerTransport{
		base:    http.DefaultTransport,
		token:   c.token,
		headers: c.headers,
	}}
	client := sdk.NewClient(&sdk.Implementation{Name: clientName}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             c.url,
		HTTPClient:           httpClient,
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect to MCP server: %w", err)
	}
	defer func() { _ = session.Close() }()

	return fn(ctx, session)
}

// toPlain turns an SDK value into plain JSON data (maps, slices, strings, numbers) so it can be
// stored in node output and mapped by later nodes.
func toPlain(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

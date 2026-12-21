package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	clientName            = "fuse"
	defaultTimeoutSeconds = 30
	// maxResponseBytes caps each HTTP response body read from the server, so a server cannot
	// make the engine buffer an unbounded reply.
	maxResponseBytes = 16 << 20
)

// responseLimit is maxResponseBytes, as a variable so tests can lower it.
var responseLimit int64 = maxResponseBytes

var (
	// ErrURLRequired is returned when the server url input is missing
	ErrURLRequired = errors.New("url is required")
	// ErrResponseTooLarge is returned when a server response is larger than maxResponseBytes
	ErrResponseTooLarge = fmt.Errorf("MCP server response is larger than %d bytes", maxResponseBytes)
)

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
	limit   int64
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	limit := t.limit
	if limit <= 0 {
		limit = maxResponseBytes
	}
	resp.Body = &limitedBody{body: resp.Body, left: limit}
	return resp, nil
}

// limitedBody fails the read once more than left bytes came from the server, instead of
// silently truncating the response.
type limitedBody struct {
	body io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, _ := b.body.Read(one[:]); n > 0 {
			return 0, ErrResponseTooLarge
		}
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.body.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *limitedBody) Close() error { return b.body.Close() }

// withSession connects to the server, runs fn and closes the session. One session per call keeps
// the function stateless, so it behaves the same on every replica.
func withSession(c connection, fn func(ctx context.Context, cs *sdk.ClientSession) error) error {
	return withSessionCtx(context.Background(), c, fn)
}

// withSessionCtx is withSession under a parent context, so a cancelled run stops the call.
func withSessionCtx(parent context.Context, c connection, fn func(ctx context.Context, cs *sdk.ClientSession) error) error {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()

	httpClient := &http.Client{Transport: &headerTransport{
		base:    http.DefaultTransport,
		token:   c.token,
		headers: c.headers,
		limit:   responseLimit,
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

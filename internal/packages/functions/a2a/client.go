package a2a

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"
	"github.com/open-source-cloud/fuse/internal/packages/netguard"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	dialTimeout = 20 * time.Second
	// maxResponseBytes caps each HTTP response read from an agent.
	maxResponseBytes = 16 << 20
)

var (
	// ErrURLRequired is returned when the url input is missing
	ErrURLRequired = errors.New("url is required")
	// ErrBadURL is returned when the url input is not an http or https address
	ErrBadURL = errors.New("url must be an http or https address")
	// ErrOtherHost is returned when a node has credentials and the agent card sends calls elsewhere
	ErrOtherHost = errors.New("the agent card sends calls to another address, which must not get this node's token or headers")
	// ErrResponseTooLarge is returned when an agent's response is larger than maxResponseBytes
	ErrResponseTooLarge = fmt.Errorf("the agent's response is larger than %d bytes", maxResponseBytes)
)

// connection is the parsed connection input of a node
type connection struct {
	url     *url.URL
	token   string
	headers map[string]string
	timeout time.Duration
}

func connectionFrom(input *workflow.FunctionInput) (connection, error) {
	c := connection{
		token:   input.GetStr("token"),
		headers: input.GetMapStr("headers"),
		timeout: time.Duration(input.GetInt("timeout")) * time.Second,
	}
	if c.timeout <= 0 {
		c.timeout = defaultTimeout
	}
	address := strings.TrimSpace(input.GetStr("url"))
	if address == "" {
		return c, ErrURLRequired
	}
	// The library also reads cards from file:// addresses, which would open the engine's disk.
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return c, ErrBadURL
	}
	c.url = u
	return c, nil
}

func (c connection) hasCredentials() bool { return c.token != "" || len(c.headers) > 0 }

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// agent is an open connection to one agent
type agent struct {
	client *a2aclient.Client
	http   *http.Transport
}

func (a *agent) close() {
	_ = a.client.Destroy()
	a.http.CloseIdleConnections()
}

// connect reads the agent card and opens a client for the protocol version and transport it names.
func (p *a2aPkg) connect(ctx context.Context, conn connection) (*agent, error) {
	dialer := &net.Dialer{Timeout: dialTimeout, Control: netguard.Control(p.AllowedPrivateNetworks)}
	// No proxy: the address check must see the agent's address, not the proxy's.
	base := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: dialTimeout,
		ForceAttemptHTTP2:   true,
	}
	httpClient := &http.Client{Transport: &agentTransport{base: base, conn: conn}}

	resolver := &agentcard.Resolver{Client: httpClient, CardParser: a2av0.NewAgentCardParser()}
	card, err := resolver.Resolve(ctx, conn.url.String())
	if err != nil {
		return nil, fmt.Errorf("read the agent card: %w", withoutURL(err))
	}
	if err := checkInterfaces(card, conn); err != nil {
		return nil, err
	}
	client, err := a2aclient.NewFactory(
		a2aclient.WithDefaultsDisabled(),
		a2aclient.WithJSONRPCTransport(httpClient),
		a2aclient.WithRESTTransport(httpClient),
		a2av0.WithJSONRPCTransport(a2av0.JSONRPCTransportConfig{Client: httpClient}),
		a2av0.WithRESTTransport(a2av0.RESTTransportConfig{Client: httpClient}),
	).CreateFromCard(ctx, card)
	if err != nil {
		return nil, fmt.Errorf("connect to the agent: %w", err)
	}
	return &agent{client: client, http: base}, nil
}

// checkInterfaces keeps only the http and https addresses of the card, and when the node has
// credentials only those of the host the author wrote.
func checkInterfaces(card *sdk.AgentCard, conn connection) error {
	kept := make([]*sdk.AgentInterface, 0, len(card.SupportedInterfaces))
	otherHost := ""
	for _, i := range card.SupportedInterfaces {
		if i == nil {
			continue
		}
		u, err := url.Parse(i.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		if conn.hasCredentials() && !sameOrigin(u, conn.url) {
			otherHost = u.Scheme + "://" + u.Host
			continue
		}
		kept = append(kept, i)
	}
	if len(kept) == 0 && otherHost != "" {
		return fmt.Errorf("%w: %s", ErrOtherHost, otherHost)
	}
	card.SupportedInterfaces = kept
	return nil
}

// agentTransport adds the node's credentials to requests for the host the author wrote, never to
// a host named by the card or by a redirect, and limits the size of responses.
type agentTransport struct {
	base http.RoundTripper
	conn connection
}

// RoundTrip implements http.RoundTripper
func (t *agentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if sameOrigin(req.URL, t.conn.url) {
		req = req.Clone(req.Context())
		for k, v := range t.conn.headers {
			req.Header.Set(k, v)
		}
		if t.conn.token != "" {
			req.Header.Set("Authorization", "Bearer "+t.conn.token)
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxResponseBytes}
	return resp, nil
}

// limitedBody fails a response that is too large, instead of cutting it silently.
type limitedBody struct {
	io.ReadCloser
	left int64
}

// Read implements io.Reader
func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return 0, ErrResponseTooLarge
	}
	return n, err
}

// withoutURL removes the URL from a client error, since it may carry a key in its query.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

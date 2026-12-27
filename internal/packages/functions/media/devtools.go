package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const schemeHTTPS = "https"

const (
	dialTimeout = 30 * time.Second
	// maxMessage is the largest answer of the browser, which is one frame in base64.
	maxMessage = 64 << 20
	// writeTimeout is for a command on its way to the browser, with a file of the page in it.
	writeTimeout = 30 * time.Second
)

var (
	// ErrNoBrowser is returned when a node needs a browser and none is set
	ErrNoBrowser = errors.New("animate needs a browser: set MEDIA_BROWSER_URL or MEDIA_BROWSER_PATH, see docs/packages/media.md")
	// ErrBrowserURL is returned for a browser address that is not a ws, wss, http or https URL
	ErrBrowserURL = errors.New("MEDIA_BROWSER_URL must be a ws, wss, http or https address")
	// ErrBrowserGone is returned when the connection with the browser ends before the work
	ErrBrowserGone = errors.New("the browser closed the connection")
)

// devtools talks to a Chromium over the Chrome DevTools Protocol.
type devtools struct {
	conn *websocket.Conn
	// own says that the browser was opened for this connection, so it is closed at the end.
	own bool

	mu      sync.Mutex
	last    int64
	waiting map[int64]chan reply
	// handlers get the events of each tab, in the order they happen, and must not block.
	handlers map[string]func(method string, params json.RawMessage)
	gone     chan struct{}
}

type reply struct {
	result json.RawMessage
	err    error
}

type message struct {
	ID      int64  `json:"id,omitempty"`
	Session string `json:"sessionId,omitempty"`
	Method  string `json:"method,omitempty"`
	Params  any    `json:"params,omitempty"`
}

type received struct {
	ID      int64           `json:"id"`
	Session string          `json:"sessionId"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// dialBrowser connects to the browser at address. A host alone is a Chromium that goes on running,
// and an address with a path, such as the one of a hosted service, is a browser of this connection.
func dialBrowser(ctx context.Context, address, token string) (*devtools, error) {
	if address == "" {
		return nil, ErrNoBrowser
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return nil, ErrBrowserURL
	}
	switch u.Scheme {
	case "ws", "http":
		u.Scheme = "ws"
	case "wss", schemeHTTPS:
		u.Scheme = "wss"
	default:
		return nil, ErrBrowserURL
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	if token != "" {
		opts.HTTPHeader.Set("Authorization", "Bearer "+token)
	}
	own := strings.Trim(u.Path, "/") != ""
	if !own {
		// Chromium answers only to an address or to localhost, and not to the name of a container.
		opts.Host = "localhost"
		if u.Path, err = browserPath(dialCtx, *u, opts.HTTPHeader); err != nil {
			return nil, fmt.Errorf("connect to the browser at %s: %w", u.Host, withoutURL(err))
		}
	}
	conn, resp, err := websocket.Dial(dialCtx, u.String(), opts)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, fmt.Errorf("connect to the browser at %s: it answered %d", u.Host, resp.StatusCode)
		}
		return nil, fmt.Errorf("connect to the browser at %s: %w", u.Host, withoutURL(err))
	}
	conn.SetReadLimit(maxMessage)
	d := &devtools{
		conn: conn, own: own, waiting: map[int64]chan reply{},
		handlers: map[string]func(string, json.RawMessage){}, gone: make(chan struct{}),
	}
	go d.read(context.WithoutCancel(ctx)) // until close, so that a tab can still be closed after a timeout
	return d, nil
}

// browserPath asks a running Chromium for the path of its DevTools connection.
func browserPath(ctx context.Context, u url.URL, header http.Header) (string, error) {
	u.Scheme = map[string]string{"ws": "http", "wss": "https"}[u.Scheme]
	u.Path, u.RawQuery = "/json/version", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header, req.Host = header.Clone(), "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var version struct {
		URL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&version); err != nil || resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("/json/version answered %d, so it is not a Chromium with remote debugging", resp.StatusCode)
	}
	socket, err := url.Parse(version.URL)
	if err != nil || socket.Path == "" {
		return "", errors.New("/json/version has no address")
	}
	return socket.Path, nil
}

// withoutURL drops the address from a network error, because its query may have a token.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// read hands out what the browser sends until the connection ends.
func (d *devtools) read(ctx context.Context) {
	defer close(d.gone)
	for {
		_, data, err := d.conn.Read(ctx)
		if err != nil {
			return
		}
		var m received
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		d.mu.Lock()
		waiting, handler := d.waiting[m.ID], d.handlers[m.Session]
		delete(d.waiting, m.ID)
		d.mu.Unlock()
		switch {
		case waiting != nil && m.Error != nil:
			waiting <- reply{err: errors.New(m.Error.Message)}
		case waiting != nil:
			waiting <- reply{result: m.Result}
		case m.Method != "" && handler != nil:
			handler(m.Method, m.Params)
		}
	}
}

// send starts a command and returns where its answer arrives.
func (d *devtools) send(ctx context.Context, session, method string, params any) (<-chan reply, error) {
	answer := make(chan reply, 1)
	d.mu.Lock()
	d.last++
	id := d.last
	d.waiting[id] = answer
	d.mu.Unlock()
	data, err := json.Marshal(message{ID: id, Session: session, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// The connection closes when the context of a write ends, and the other tabs still use it.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := d.conn.Write(writeCtx, websocket.MessageText, data); err != nil {
		return nil, fmt.Errorf("%s: %w", method, errors.Join(ErrBrowserGone, ctx.Err()))
	}
	return answer, nil
}

// call runs a command and reads its answer into result, which may be nil.
func (d *devtools) call(ctx context.Context, session, method string, params, result any) error {
	answer, err := d.send(ctx, session, method, params)
	if err != nil {
		return err
	}
	select {
	case r := <-answer:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(r.result, result)
	case <-d.gone:
		return ErrBrowserGone
	case <-ctx.Done():
		return ctx.Err()
	}
}

// on sets who gets the events of a tab.
func (d *devtools) on(session string, handler func(method string, params json.RawMessage)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.handlers[session] = handler
}

// close ends the connection, and the browser when it was opened for it: a service charges for it
// until then.
func (d *devtools) close() {
	if d.own {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.call(ctx, "", "Browser.close", nil, nil)
	}
	_ = d.conn.CloseNow()
	<-d.gone
}

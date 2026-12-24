package playwright

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

const connectTimeout = 30 * time.Second

// ErrBadCDPURL is returned for a remote browser address that is not a ws, wss, http or https URL.
var ErrBadCDPURL = errors.New("the remote browser address must be a ws, wss, http or https URL")

// anyURL matches the addresses Playwright quotes in connection errors.
var anyURL = regexp.MustCompile(`(?i)\b(?:wss?|https?)://\S+`)

// remote opens browsers over the Chrome DevTools Protocol. Each connection is one browser, because
// services such as Cloudflare Browser Run end a browser that stays idle and charge for its time.
type remote struct {
	url   string
	host  string
	token string
}

func newRemote(address, token string) (*remote, error) {
	u, err := url.Parse(address)
	// The parse error would quote the address, which can carry a token in its query.
	if err != nil || u.Host == "" {
		return nil, ErrBadCDPURL
	}
	switch u.Scheme {
	case "ws", "wss", "http", "https":
	default:
		return nil, ErrBadCDPURL
	}
	return &remote{url: address, host: u.Host, token: token}, nil
}

func (r *remote) connect(ctx context.Context, chromium pw.BrowserType) (pw.Browser, error) {
	timeout := connectTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	if timeout < time.Millisecond {
		return nil, context.DeadlineExceeded
	}
	opts := pw.BrowserTypeConnectOverCDPOptions{Timeout: pw.Float(float64(timeout.Milliseconds()))}
	if r.token != "" {
		opts.Headers = map[string]string{"Authorization": "Bearer " + r.token}
	}
	b, err := chromium.ConnectOverCDP(r.url, opts)
	if err != nil {
		return nil, fmt.Errorf("connect to the remote browser at %s: %s", r.host, r.redact(err.Error()))
	}
	return b, nil
}

// redact keeps the address and the token out of errors, which reach the workflow and the logs.
func (r *remote) redact(message string) string {
	message = anyURL.ReplaceAllString(message, "[address]")
	if r.token != "" {
		message = strings.ReplaceAll(message, r.token, "[token]")
	}
	return message
}

// closeRemote ends the remote browser. Browser.Close alone only disconnects from it, and the
// service would keep it open, and charge for it, until its idle timeout.
func closeRemote(b pw.Browser) error {
	if s, err := b.NewBrowserCDPSession(); err == nil {
		// The browser may drop the connection before it answers, so the error says nothing.
		_, _ = s.Send("Browser.close", nil)
	}
	return b.Close()
}

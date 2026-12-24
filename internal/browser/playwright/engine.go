// Package playwright is the Playwright implementation of the browser engine (ADR-0025).
package playwright

import (
	"context"
	"errors"
	"fmt"
	"sync"

	pw "github.com/mxschmitt/playwright-go"

	"github.com/open-source-cloud/fuse/pkg/browser"
)

// Options configures the engine.
type Options struct {
	// DriverDirectory is where the Playwright driver lives. Empty uses the default location
	// (or PLAYWRIGHT_DRIVER_PATH).
	DriverDirectory string
	// ExecutablePath overrides the Chromium binary. Empty uses the one Playwright installed.
	ExecutablePath string
	// Headless runs without a window. It should stay true on servers.
	Headless bool
	// RequestCheck, when set, runs on every request and websocket a page opens; a request it
	// rejects is aborted. It closes most gaps a goto check leaves (subresources, scripted
	// fetches, navigation started by clicks), but Playwright does not route redirect hops.
	RequestCheck browser.URLCheck
	// Proxy, when set, is the proxy server every Chromium connection goes through, loopback
	// included (issue #155). The worker points it at its egress proxy, which checks the address
	// each connection really dials, so redirects and DNS rebinding cannot reach private networks.
	Proxy string
	// CDPURL, when set, is the DevTools address of a browser that runs elsewhere, such as
	// Cloudflare Browser Run. No local Chromium starts: every session connects to this address
	// and closes the remote browser when it ends. ExecutablePath, Headless and Proxy do not
	// apply, so the remote side decides which networks the browser can reach.
	CDPURL string
	// CDPToken, when set, is sent to CDPURL as a bearer token.
	CDPToken string
}

// Engine gives each session its own browser context, in one local Chromium process or in a
// remote browser opened for that session.
type Engine struct {
	pw *pw.Playwright
	// browser is the local Chromium. It is nil when sessions use a remote browser.
	browser      pw.Browser
	remote       *remote
	requestCheck browser.URLCheck
}

var _ browser.Engine = (*Engine)(nil)

// New starts the Playwright driver, and Chromium unless the browser is remote.
func New(opts Options) (*Engine, error) {
	var far *remote
	if opts.CDPURL != "" {
		var err error
		if far, err = newRemote(opts.CDPURL, opts.CDPToken); err != nil {
			return nil, err
		}
	}
	p, err := pw.Run(&pw.RunOptions{DriverDirectory: opts.DriverDirectory, SkipInstallBrowsers: true})
	if err != nil {
		return nil, fmt.Errorf("start playwright: %w", err)
	}
	if far != nil {
		return &Engine{pw: p, remote: far, requestCheck: opts.RequestCheck}, nil
	}
	launch := pw.BrowserTypeLaunchOptions{Headless: pw.Bool(opts.Headless)}
	if opts.ExecutablePath != "" {
		launch.ExecutablePath = pw.String(opts.ExecutablePath)
	}
	if opts.Proxy != "" {
		// <-loopback> removes Chromium's implicit bypass for localhost and 127.0.0.1.
		launch.Proxy = &pw.Proxy{Server: opts.Proxy, Bypass: pw.String("<-loopback>")}
		// WebRTC can open UDP sockets outside the proxy; keep it on proxied TCP only.
		launch.Args = []string{"--webrtc-ip-handling-policy=disable_non_proxied_udp", "--force-webrtc-ip-handling-policy"}
	}
	b, err := p.Chromium.Launch(launch)
	if err != nil {
		_ = p.Stop()
		return nil, fmt.Errorf("launch chromium: %w", err)
	}
	return &Engine{pw: p, browser: b, requestCheck: opts.RequestCheck}, nil
}

// NewSession opens an isolated browser context (own cookies and storage) with one page.
// The session closes itself when ctx ends, which aborts any step in progress.
func (e *Engine) NewSession(ctx context.Context, opts browser.SessionOptions) (browser.Session, error) {
	// Downloads and service workers are off: a run only reads pages, and a service worker can
	// keep making requests outside the page's routes.
	ctxOpts := pw.BrowserNewContextOptions{
		AcceptDownloads: pw.Bool(false),
		ServiceWorkers:  pw.ServiceWorkerPolicyBlock,
	}
	if opts.UserAgent != "" {
		ctxOpts.UserAgent = pw.String(opts.UserAgent)
	}
	if opts.Viewport != nil {
		ctxOpts.Viewport = &pw.Size{Width: opts.Viewport.Width, Height: opts.Viewport.Height}
	}
	b, closeBrowser, err := e.sessionBrowser(ctx)
	if err != nil {
		return nil, err
	}
	bctx, err := b.NewContext(ctxOpts)
	if err != nil {
		_ = closeBrowser()
		return nil, fmt.Errorf("new browser context: %w", err)
	}
	closeAll := func() error { return errors.Join(bctx.Close(), closeBrowser()) }
	if err := e.guardRequests(ctx, bctx); err != nil {
		_ = closeAll()
		return nil, err
	}
	page, err := bctx.NewPage()
	if err != nil {
		_ = closeAll()
		return nil, fmt.Errorf("new page: %w", err)
	}
	s := &session{page: page, closeAll: closeAll, done: make(chan struct{})}
	if opts.StepTimeout > 0 {
		// Passed on every call: playwright-go locators do not apply the page default timeout.
		s.timeout = pw.Float(float64(opts.StepTimeout.Milliseconds()))
		page.SetDefaultNavigationTimeout(*s.timeout)
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.done:
		}
	}()
	return s, nil
}

// sessionBrowser returns the browser of a new session and how to let go of it.
func (e *Engine) sessionBrowser(ctx context.Context) (pw.Browser, func() error, error) {
	if e.remote == nil {
		return e.browser, func() error { return nil }, nil
	}
	b, err := e.remote.connect(ctx, e.pw.Chromium)
	if err != nil {
		return nil, nil, err
	}
	return b, func() error { return closeRemote(b) }, nil
}

// guardRequests routes every request and websocket of the context through the request check.
func (e *Engine) guardRequests(ctx context.Context, bctx pw.BrowserContext) error {
	if e.requestCheck == nil {
		return nil
	}
	err := bctx.Route("**/*", func(route pw.Route) {
		if e.requestCheck(ctx, route.Request().URL()) != nil {
			_ = route.Abort("blockedbyclient")
			return
		}
		_ = route.Continue()
	})
	if err != nil {
		return fmt.Errorf("guard requests: %w", err)
	}
	err = bctx.RouteWebSocket("**/*", func(ws pw.WebSocketRoute) {
		if e.requestCheck(ctx, ws.URL()) != nil {
			ws.Close()
			return
		}
		_, _ = ws.ConnectToServer()
	})
	if err != nil {
		return fmt.Errorf("guard websockets: %w", err)
	}
	return nil
}

// Close stops Chromium and the driver.
func (e *Engine) Close() error {
	if e.browser == nil {
		return e.pw.Stop()
	}
	return errors.Join(e.browser.Close(), e.pw.Stop())
}

type session struct {
	page      pw.Page
	closeAll  func() error
	timeout   *float64
	closeOnce sync.Once
	done      chan struct{}
	closeErr  error
}

func (s *session) Goto(_ context.Context, url string) error {
	_, err := s.page.Goto(url, pw.PageGotoOptions{WaitUntil: pw.WaitUntilStateLoad, Timeout: s.timeout})
	return err
}

func (s *session) Click(_ context.Context, selector string) error {
	return s.page.Locator(selector).First().Click(pw.LocatorClickOptions{Timeout: s.timeout})
}

func (s *session) Fill(_ context.Context, selector, value string) error {
	return s.page.Locator(selector).First().Fill(value, pw.LocatorFillOptions{Timeout: s.timeout})
}

func (s *session) Press(_ context.Context, selector, key string) error {
	return s.page.Locator(selector).First().Press(key, pw.LocatorPressOptions{Timeout: s.timeout})
}

func (s *session) WaitFor(_ context.Context, selector string) error {
	return s.page.Locator(selector).First().WaitFor(pw.LocatorWaitForOptions{Timeout: s.timeout})
}

func (s *session) Text(_ context.Context, selector string) (string, error) {
	if selector == "" {
		selector = "body"
	}
	return s.page.Locator(selector).First().InnerText(pw.LocatorInnerTextOptions{Timeout: s.timeout})
}

func (s *session) HTML(_ context.Context, selector string) (string, error) {
	if selector == "" {
		return s.page.Content()
	}
	v, err := s.page.Locator(selector).First().Evaluate("el => el.outerHTML", nil, pw.LocatorEvaluateOptions{Timeout: s.timeout})
	if err != nil {
		return "", err
	}
	html, _ := v.(string)
	return html, nil
}

// extractScript reads fields with CSS selectors inside each row (or the document).
const extractScript = `({rows, fields}) => {
  const scopes = rows ? Array.from(document.querySelectorAll(rows)) : [document];
  return scopes.map(scope => {
    const out = {};
    for (const [name, f] of Object.entries(fields)) {
      const el = f.selector ? scope.querySelector(f.selector) : (scope === document ? document.body : scope);
      if (!el) { out[name] = null; continue; }
      out[name] = f.attribute ? el.getAttribute(f.attribute) : (el.innerText ?? el.textContent ?? '').trim();
    }
    return out;
  });
}`

func (s *session) Extract(_ context.Context, rows string, fields map[string]browser.FieldSelector) ([]map[string]any, error) {
	// playwright-go serializes only plain maps, slices and scalars.
	spec := make(map[string]any, len(fields))
	for name, f := range fields {
		spec[name] = map[string]any{"selector": f.Selector, "attribute": f.Attribute}
	}
	v, err := s.page.Evaluate(extractScript, map[string]any{"rows": rows, "fields": spec})
	if err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("extract returned %T", v)
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		out = append(out, m)
	}
	return out, nil
}

func (s *session) Screenshot(_ context.Context, fullPage bool) ([]byte, error) {
	return s.page.Screenshot(pw.PageScreenshotOptions{FullPage: pw.Bool(fullPage), Type: pw.ScreenshotTypePng, Timeout: s.timeout})
}

func (s *session) URL() string { return s.page.URL() }

func (s *session) Title(_ context.Context) (string, error) { return s.page.Title() }

func (s *session) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		s.closeErr = s.closeAll()
	})
	return s.closeErr
}

//go:build browser

// Run with a Playwright driver and Chromium installed:
//
//	go test -tags browser ./internal/browser/playwright/
//
// PLAYWRIGHT_DRIVER_PATH and BROWSER_EXECUTABLE_PATH override the default locations.
package playwright

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/browser/egress"
	"github.com/open-source-cloud/fuse/pkg/browser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPage = `<!doctype html><html><head><title>Shop</title></head><body>
<h1>Products</h1>
<input id="q"><button id="go" onclick="document.getElementById('out').innerText='searched ' + document.getElementById('q').value">Go</button>
<p id="out"></p>
<ul>
  <li><span class="name">Lamp</span> <a href="/p/1">view</a></li>
  <li><span class="name">Desk</span> <a href="/p/2">view</a></li>
</ul>
</body></html>`

func TestEngine_RunsStepsInChromium(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(testPage))
	}))
	defer srv.Close()

	engine, err := New(Options{
		DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"),
		ExecutablePath:  os.Getenv("BROWSER_EXECUTABLE_PATH"),
		Headless:        true,
	})
	require.NoError(t, err)
	defer func() { _ = engine.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := browser.Run(ctx, engine, browser.SessionOptions{StepTimeout: 5 * time.Second}, []browser.Step{
		{Action: browser.ActionGoto, URL: srv.URL},
		{Action: browser.ActionFill, Selector: "#q", Value: "lamp"},
		{Action: browser.ActionClick, Selector: "#go"},
		{Action: browser.ActionText, Selector: "#out", Name: "search"},
		{Action: browser.ActionExtract, Selector: "li", Fields: map[string]string{"name": ".name", "link": "a@href"}, Name: "products"},
		{Action: browser.ActionExtract, Fields: map[string]string{"heading": "h1"}, Name: "page"},
		{Action: browser.ActionHTML, Selector: "h1", Name: "headingHTML"},
		{Action: browser.ActionScreenshot},
	}, nil)

	require.NoError(t, err)
	assert.Equal(t, "Shop", res.Title)
	assert.Equal(t, "searched lamp", res.Results["search"])
	assert.Equal(t, []map[string]any{{"name": "Lamp", "link": "/p/1"}, {"name": "Desk", "link": "/p/2"}}, res.Results["products"])
	assert.Equal(t, map[string]any{"heading": "Products"}, res.Results["page"])
	assert.Equal(t, "<h1>Products</h1>", res.Results["headingHTML"])
	assert.NotEmpty(t, res.Results["screenshot"])
}

func TestEngine_StepTimeoutFailsTheRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testPage))
	}))
	defer srv.Close()
	engine, err := New(Options{DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"), ExecutablePath: os.Getenv("BROWSER_EXECUTABLE_PATH"), Headless: true})
	require.NoError(t, err)
	defer func() { _ = engine.Close() }()

	_, err = browser.Run(context.Background(), engine, browser.SessionOptions{StepTimeout: 500 * time.Millisecond}, []browser.Step{
		{Action: browser.ActionGoto, URL: srv.URL},
		{Action: browser.ActionClick, Selector: "#does-not-exist"},
	}, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "step 1 (click)")
}

func TestEngine_RequestCheckBlocksSubresourcesAndNavigation(t *testing.T) {
	var internalHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/internal/", func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte("secret"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>Page</title><img src="/internal/pixel.png">` +
			`<script>fetch('/internal/api').catch(() => {})</script><p>ok</p>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	engine, err := New(Options{
		DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"),
		ExecutablePath:  os.Getenv("BROWSER_EXECUTABLE_PATH"),
		Headless:        true,
		RequestCheck: func(_ context.Context, url string) error {
			if strings.Contains(url, "/internal/") {
				return browser.ErrURLNotAllowed
			}
			return nil
		},
	})
	require.NoError(t, err)
	defer func() { _ = engine.Close() }()
	opts := browser.SessionOptions{StepTimeout: 5 * time.Second}

	res, err := browser.Run(context.Background(), engine, opts, []browser.Step{
		{Action: browser.ActionGoto, URL: srv.URL},
		{Action: browser.ActionWaitFor, Selector: "p"},
		{Action: browser.ActionText, Selector: "p"},
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "ok", res.Results["text"])

	_, err = browser.Run(context.Background(), engine, opts, []browser.Step{
		{Action: browser.ActionGoto, URL: srv.URL},
		{Action: browser.ActionGoto, URL: srv.URL + "/internal/admin"},
	}, nil)
	require.Error(t, err, "a goto the request check rejects fails")

	assert.Zero(t, internalHits.Load(), "no blocked request reached the server")
}

func TestEngine_ProxyBlocksRedirectsToBlockedAddresses(t *testing.T) {
	var internalHits atomic.Int32
	internalLn, err := net.Listen("tcp", "127.0.0.2:0")
	require.NoError(t, err)
	internal := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte("metadata"))
	}))
	internal.Listener = internalLn
	internal.Start()
	defer internal.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, internal.URL+"/latest/meta-data", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>Public</title><p>ok</p>`))
	}))
	defer public.Close()

	// 127.0.0.1 plays a public host, 127.0.0.2 an internal one.
	proxy, err := egress.Start(func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") })
	require.NoError(t, err)
	defer func() { _ = proxy.Close() }()
	engine, err := New(Options{
		DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"),
		ExecutablePath:  os.Getenv("BROWSER_EXECUTABLE_PATH"),
		Headless:        true,
		Proxy:           proxy.URL(),
	})
	require.NoError(t, err)
	defer func() { _ = engine.Close() }()
	opts := browser.SessionOptions{StepTimeout: 5 * time.Second}

	res, err := browser.Run(context.Background(), engine, opts, []browser.Step{
		{Action: browser.ActionGoto, URL: public.URL},
		{Action: browser.ActionText, Selector: "p"},
	}, nil)
	require.NoError(t, err, "allowed hosts load through the proxy")
	assert.Equal(t, "ok", res.Results["text"])

	res, err = browser.Run(context.Background(), engine, opts, []browser.Step{
		{Action: browser.ActionGoto, URL: public.URL + "/redirect"},
		{Action: browser.ActionText},
	}, nil)
	if err == nil {
		assert.NotContains(t, res.Results["text"], "metadata")
	}
	assert.Zero(t, internalHits.Load(), "the redirect hop never reached the blocked address")
}

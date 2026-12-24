//go:build browser

package playwright

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/browser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const remoteToken = "remote-test-token"

// remoteService stands in for a remote browser service: each connection with the right token gets
// a Chromium of its own.
type remoteService struct {
	srv     *httptest.Server
	binary  string
	mu      sync.Mutex
	started int
	exited  chan struct{}
}

func startRemoteService(t *testing.T) *remoteService {
	t.Helper()
	binary := os.Getenv("BROWSER_EXECUTABLE_PATH")
	if binary == "" {
		local, err := New(Options{DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"), Headless: true})
		require.NoError(t, err)
		binary = local.pw.Chromium.ExecutablePath()
		require.NoError(t, local.Close())
	}
	s := &remoteService{binary: binary, exited: make(chan struct{}, 8)}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+remoteToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.serve(t, w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *remoteService) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	cmd := exec.Command(s.binary, "--headless", "--no-sandbox", "--remote-debugging-port=0", "--user-data-dir="+t.TempDir(), "about:blank") // #nosec G204 -- the test browser
	stderr, err := cmd.StderrPipe()
	if err != nil || cmd.Start() != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	s.mu.Lock()
	s.started++
	s.mu.Unlock()

	var target *url.URL
	for lines := bufio.NewScanner(stderr); target == nil && lines.Scan(); {
		if i := strings.Index(lines.Text(), "ws://"); i >= 0 {
			target, _ = url.Parse(lines.Text()[i:])
		}
	}
	go func() {
		_, _ = io.Copy(io.Discard, stderr)
		_ = cmd.Wait()
		s.exited <- struct{}{}
	}()
	if target == nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL = &url.URL{Scheme: "http", Host: target.Host, Path: target.Path}
		pr.Out.Host = target.Host
	}}
	proxy.ServeHTTP(w, r)
}

func (s *remoteService) url() string {
	return "ws" + strings.TrimPrefix(s.srv.URL, "http") + "/devtools/browser?secret=in-the-address"
}

func newRemoteEngine(t *testing.T, address, token string, check browser.URLCheck) *Engine {
	t.Helper()
	engine, err := New(Options{DriverDirectory: os.Getenv("PLAYWRIGHT_DRIVER_PATH"), CDPURL: address, CDPToken: token, RequestCheck: check})
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

func TestEngine_RemoteBrowserPerSession(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(testPage))
	}))
	defer site.Close()
	service := startRemoteService(t)
	engine := newRemoteEngine(t, service.url(), remoteToken, func(context.Context, string) error { return nil })
	assert.Zero(t, service.started, "no browser may start before a session needs it")

	for run := 1; run <= 2; run++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		res, err := browser.Run(ctx, engine, browser.SessionOptions{StepTimeout: 10 * time.Second}, []browser.Step{
			{Action: browser.ActionGoto, URL: site.URL},
			{Action: browser.ActionFill, Selector: "#q", Value: "lamp"},
			{Action: browser.ActionClick, Selector: "#go"},
			{Action: browser.ActionText, Selector: "#out", Name: "search"},
			{Action: browser.ActionExtract, Selector: "li", Fields: map[string]string{"name": ".name", "link": "a@href"}, Name: "products"},
			{Action: browser.ActionScreenshot},
		}, nil)
		cancel()

		require.NoError(t, err)
		assert.Equal(t, "Shop", res.Title)
		assert.Equal(t, "searched lamp", res.Results["search"])
		assert.Equal(t, []map[string]any{{"name": "Lamp", "link": "/p/1"}, {"name": "Desk", "link": "/p/2"}}, res.Results["products"])
		assert.NotEmpty(t, res.Results["screenshot"])
		assert.Equal(t, run, service.started)
		select {
		case <-service.exited:
		case <-time.After(10 * time.Second):
			t.Fatal("the remote browser is still running after the session ended")
		}
	}
}

func TestEngine_RemoteBrowserKeepsTheRequestCheck(t *testing.T) {
	service := startRemoteService(t)
	engine := newRemoteEngine(t, service.url(), remoteToken, browser.PublicRequestCheck())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := browser.Run(ctx, engine, browser.SessionOptions{StepTimeout: 5 * time.Second}, []browser.Step{
		{Action: browser.ActionGoto, URL: "http://127.0.0.1:1/"},
	}, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "ERR_BLOCKED_BY_CLIENT")
}

func TestEngine_RemoteBrowserErrorHidesTheAddressAndTheToken(t *testing.T) {
	service := startRemoteService(t)
	engine := newRemoteEngine(t, service.url(), "wrong-token", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := engine.NewSession(ctx, browser.SessionOptions{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "connect to the remote browser at 127.0.0.1")
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "in-the-address")
	assert.NotContains(t, err.Error(), "wrong-token")
	assert.Zero(t, service.started)
}

package media_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/font/gofont/gobold"

	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// browsers are the names of the Chromium the tests look for, after FUSE_TEST_BROWSER.
var browsers = []string{"chrome-headless-shell", "headless-shell", "chromium", "chromium-browser", "google-chrome"}

// findBrowser returns the path of a Chromium for the test.
func findBrowser(t *testing.T) string {
	t.Helper()
	requireFFmpeg(t)
	program := os.Getenv("FUSE_TEST_BROWSER")
	for i := 0; program == "" && i < len(browsers); i++ {
		program, _ = exec.LookPath(browsers[i])
	}
	if program == "" {
		t.Skip("there is no Chromium: set FUSE_TEST_BROWSER to its path")
	}
	return program
}

// startBrowser runs a Chromium for the test and returns its address.
func startBrowser(t *testing.T) string {
	t.Helper()
	program := findBrowser(t)
	// Not t.TempDir: the processes of the browser may still write for a moment after it is killed.
	profile, err := os.MkdirTemp("", "fuse-browser-")
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return os.RemoveAll(profile) == nil }, 10*time.Second, 50*time.Millisecond)
	})
	cmd := exec.Command(program, "--headless", "--no-sandbox", "--disable-gpu", "--remote-debugging-port=0", "--user-data-dir="+profile, "about:blank")
	stderr, err := cmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := bufio.NewScanner(stderr)
	for lines.Scan() {
		if _, address, ok := strings.Cut(lines.Text(), "DevTools listening on ws://"); ok {
			host, _, _ := strings.Cut(address, "/")
			go func() {
				for lines.Scan() { // an unread pipe would stop the browser
				}
			}()
			return "http://" + host
		}
	}
	t.Fatal("the browser did not start")
	return ""
}

const style = `<style>body{margin:0;background:#000} div{position:absolute;left:0;top:0;height:50%;background:#fff}</style>`

func TestAnimate_FilmsEveryMomentOfAPage(t *testing.T) {
	address := startBrowser(t)
	// The upper half follows onFrame and the lower one a CSS animation. Both cross the page in a second.
	page := style + `<style>@keyframes go{from{width:0} to{width:100%}} #b{top:50%;animation:go 1s linear forwards}</style><div id=a></div><div id=b></div>
<script>fuse.duration=1; fuse.onFrame=s=>{a.style.width=s*100+'%'}</script>`
	for name, tabs := range map[string]int{"one tab": 1, "three tabs": 3} {
		t.Run(name, func(t *testing.T) {
			store := newStore(t)
			out := run(t, media.Options{Files: store, BrowserURL: address, BrowserTabs: tabs}, media.AnimateFunctionID,
				map[string]any{"html": page, "output": "out.mp4", "fps": 10, "aspect": "1:1", "resolution": 240})

			require.NotContains(t, out.Data, "error")
			assert.InDelta(t, 1, out.Data["duration"], 0.001)
			assert.Equal(t, []any{240, 240}, []any{out.Data["width"], out.Data["height"]})
			path := local(t, store, "out.mp4")
			require.Len(t, times(t, path), 10)
			for frame := range 10 {
				at := float64(frame) / 10
				for _, y := range []float64{0.25, 0.75} {
					if frame > 0 {
						assertColor(t, white, pixel(t, path, frame, at-0.03, y))
					}
					assertColor(t, black, pixel(t, path, frame, at+0.03, y))
				}
			}
		})
	}
}

func TestAnimate_MovesTheClockOfThePage(t *testing.T) {
	address := startBrowser(t)
	// Each strip turns white when its clock says that half a second went by.
	page := style + `<script>
const start = [performance.now(), Date.now()], late = i => { const d = document.createElement('div'); d.style.cssText = 'height:100%;width:25%;left:' + i * 25 + '%'; document.body.append(d); };
setTimeout(() => late(0), 500);
let n = 0; const every = setInterval(() => { if (++n === 5) { late(1); clearInterval(every); } }, 100);
const seen = new Set(), check = () => { if (performance.now() - start[0] >= 500 && !seen.has(2)) { seen.add(2); late(2); } if (Date.now() - start[1] >= 500 && !seen.has(3)) { seen.add(3); late(3); } requestAnimationFrame(check); };
requestAnimationFrame(check);
</script>`
	store := newStore(t)
	out := run(t, media.Options{Files: store, BrowserURL: address}, media.AnimateFunctionID,
		map[string]any{"html": page, "output": "out.mp4", "duration": 1, "fps": 10, "aspect": "16:9", "resolution": 240, "blur": 2})

	require.NotContains(t, out.Data, "error")
	path := local(t, store, "out.mp4")
	require.Len(t, times(t, path), 10)
	for strip := range 4 {
		x := 0.125 + float64(strip)*0.25
		assertColor(t, black, pixel(t, path, 4, x, 0.5))
		assertColor(t, white, pixel(t, path, 6, x, 0.5))
	}
}

func TestAnimate_GivesThePageItsFilesAndNothingElse(t *testing.T) {
	address := startBrowser(t)
	var outside atomic.Int32
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(net.Conn, http.ConnState) { outside.Add(1) }
	server.Start()
	defer server.Close()
	page := style + `<link rel="preconnect" href="` + server.URL + `"><img src="files/half.png" style="position:absolute;width:50%;height:100%"><div id=a style="left:50%;width:50%;height:100%;background:#f00"></div>
<script>fuse.ready = (async () => {
  const tries = [fetch(fuse.data.outside), fetch('files/other.png'), fetch('https://fonts.googleapis.com/css?family=Brand'), new Promise((_, no) => { const s = new WebSocket(fuse.data.outside.replace('http', 'ws')); s.onerror = no; s.onopen = () => a.remove(); }), new Promise((ok, no) => { const i = new Image(); i.onload = ok; i.onerror = no; i.src = fuse.data.outside; })];
  const done = await Promise.allSettled(tries);
  if (done.every(d => d.status === 'rejected') && !document.cookie) a.style.background = '#00f';
})()</script>`
	store := newStore(t)
	put(t, store, "photos/half.png", halves(t, 40, 40))

	out := run(t, media.Options{Files: store, BrowserURL: address}, media.AnimateFunctionID, map[string]any{
		"html": page, "output": "out.mp4", "duration": 0.2, "fps": 10, "aspect": "1:1", "resolution": 240,
		"files": map[string]any{"half.png": "photos/half.png"}, "data": map[string]any{"outside": server.URL},
	})

	require.NotContains(t, out.Data, "error")
	path := local(t, store, "out.mp4")
	assertColor(t, green, pixel(t, path, 0, 0.1, 0.5))
	assertColor(t, blue, pixel(t, path, 0, 0.75, 0.5))
	assert.Zero(t, outside.Load())
}

func TestAnimate_ReelDrawsEveryKindOfScene(t *testing.T) {
	address := startBrowser(t)
	store := newStore(t)
	put(t, store, "a.png", halves(t, 90, 160))
	fonts := &googleFonts{}
	out := run(t, media.Options{Files: store, BrowserURL: address, HTTPClient: fonts.client()}, media.AnimateFunctionID, map[string]any{
		"output": "out.mp4", "fps": 10, "resolution": 240, "files": map[string]any{"a.png": "a.png"},
		"data": map[string]any{
			"brand": map[string]any{"name": "Acme", "logo": "a.png"}, "locale": "pt-BR",
			"scenes": []any{
				map[string]any{"type": "text", "text": "One *shot*.", "seconds": 0.4},
				map[string]any{"type": "list", "title": "List", "items": []any{"a", "b"}, "seconds": 0.4},
				map[string]any{"type": "images", "images": []any{"a.png", "a.png"}, "seconds": 0.4},
				map[string]any{"type": "phone", "images": []any{"a.png"}, "caption": "Hi", "seconds": 0.4},
				map[string]any{"type": "number", "title": "Sold", "value": 1250.5, "decimals": 1, "label": "orders", "seconds": 0.4},
				map[string]any{"type": "bars", "bars": []any{map[string]any{"label": "x", "value": 3}, map[string]any{"label": "y", "value": 5}}, "seconds": 0.4},
				map[string]any{"type": "end", "tagline": "Bye", "seconds": 3},
			},
		},
	})

	require.NotContains(t, out.Data, "error")
	assert.InDelta(t, 5.4, out.Data["duration"], 0.001)
	assert.Equal(t, []any{240, 426}, []any{out.Data["width"], out.Data["height"]})
	assert.Equal(t, []string{"fonts.googleapis.com/css?family=Lexend:700,400,300", "fonts.gstatic.com/s/lexend/bold.ttf"}, fonts.asked())
}

// googleFonts answers as Google Fonts does, with the Go font for every family but "Nope".
type googleFonts struct {
	mu       sync.Mutex
	requests []string
	agents   []string
	down     bool
}

func (g *googleFonts) client() *http.Client { return &http.Client{Transport: g} }

func (g *googleFonts) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

func (g *googleFonts) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.down {
		return nil, errors.New("no route to host")
	}
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	g.requests = append(g.requests, strings.TrimSuffix(r.URL.Host+r.URL.Path+"?"+query, "?"))
	g.agents = append(g.agents, r.UserAgent())
	w := httptest.NewRecorder()
	family, _, _ := strings.Cut(r.URL.Query().Get("family"), ":")
	switch {
	case family == "Nope":
		w.WriteHeader(http.StatusBadRequest)
	case family != "":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		for _, face := range []string{"400;src:url(https://fonts.gstatic.com/s/%[2]s/regular.ttf)", "700;src:url(https://fonts.gstatic.com/s/%[2]s/bold.ttf)"} {
			_, _ = fmt.Fprintf(w, "@font-face{font-family:'%[1]s';font-weight:"+face+"}\n", family, strings.ToLower(strings.ReplaceAll(family, " ", "")))
		}
	default:
		w.Header().Set("Content-Type", "font/ttf")
		_, _ = w.Write(gobold.TTF)
	}
	return w.Result(), nil
}

func TestAnimate_LoadsGoogleFontsByTheirUsualAddress(t *testing.T) {
	address := startBrowser(t)
	// The page turns blue when the text has another width than with the font of the system.
	page := style + `<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Brand:wght@700&display=swap">
<div id=a style="width:100%;height:100%;background:#f00"></div><span id=x style="font:700 40px monospace">illicit</span><span id=y style="font:700 40px Brand,monospace">illicit</span>
<script>fuse.onFrame = () => { if (Math.abs(x.offsetWidth - y.offsetWidth) > 20) a.style.background = '#00f' }</script>`
	store, fonts := newStore(t), &googleFonts{}

	out := run(t, media.Options{Files: store, BrowserURL: address, BrowserTabs: 3, HTTPClient: fonts.client()}, media.AnimateFunctionID,
		map[string]any{"html": page, "output": "out.mp4", "duration": 0.3, "fps": 10, "aspect": "1:1", "resolution": 240})

	require.NotContains(t, out.Data, "error")
	path := local(t, store, "out.mp4")
	for frame := range 3 {
		assertColor(t, blue, pixel(t, path, frame, 0.5, 0.9))
	}
	assert.Equal(t, []string{"fonts.googleapis.com/css2?family=Brand:wght@700&display=swap", "fonts.gstatic.com/s/brand/bold.ttf"}, fonts.asked())
	assert.Contains(t, fonts.agents[0], "Chrome/")
}

func TestAnimate_SaysWhenAFontIsMissing(t *testing.T) {
	address := startBrowser(t)
	link := `<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Nope"><p>hi`
	reel := func(font string) map[string]any {
		return map[string]any{"data": map[string]any{"brand": map[string]any{"font": font}, "scenes": []any{"Hi"}}}
	}
	for name, test := range map[string]struct {
		input map[string]any
		down  bool
		want  string
	}{
		"page":         {map[string]any{"html": link, "duration": 1}, false, "google fonts has no such font"},
		"reel":         {reel("Nope"), false, "google fonts has no such font"},
		"missing file": {reel("brand.woff2"), false, "brand.font: brand.woff2 is not in files"},
		"no network":   {reel("Brand"), true, "google fonts did not answer"},
	} {
		t.Run(name, func(t *testing.T) {
			fonts := &googleFonts{down: test.down}
			assert.Contains(t, fail(t, media.Options{Files: newStore(t), BrowserURL: address, HTTPClient: fonts.client()}, media.AnimateFunctionID, small(test.input)), test.want)
		})
	}
}

func TestAnimate_SaysWhatIsWrongWithThePage(t *testing.T) {
	address := startBrowser(t)
	for name, test := range map[string]struct {
		input map[string]any
		want  string
	}{
		"script fails":        {map[string]any{"html": "<script>throw new Error('no logo')</script>", "duration": 1}, "the page failed: Error: no logo"},
		"fails later":         {map[string]any{"html": "<script>fuse.onFrame = s => { if (s > 0.4) throw new Error('at the end') }</script>", "duration": 1}, "the page failed: Error: at the end"},
		"no length":           {map[string]any{"html": "<p>hi"}, "duration is required"},
		"too long":            {map[string]any{"html": "<script>fuse.duration = 1e9</script>"}, "MEDIA_MAX_DURATION"},
		"reel without scenes": {map[string]any{"data": map[string]any{}}, "data.scenes needs at least one scene"},
		"reel wrong scene":    {map[string]any{"data": map[string]any{"scenes": []any{map[string]any{"type": "dance"}}}}, "scene 1 has the type dance"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, fail(t, media.Options{Files: newStore(t), BrowserURL: address, HTTPClient: (&googleFonts{}).client()}, media.AnimateFunctionID, small(test.input)), test.want)
		})
	}
}

// small makes the video of a test quick to draw.
func small(input map[string]any) map[string]any {
	input["output"], input["fps"], input["resolution"] = "out.mp4", 10, 240
	return input
}

func TestAnimate_RefusesInputsItCannotUse(t *testing.T) {
	requireFFmpeg(t)
	for name, test := range map[string]struct {
		input map[string]any
		want  string
	}{
		"no output":     {map[string]any{"output": ""}, "output"},
		"both pages":    {map[string]any{"html": "<p>", "template": "reel"}, "not both"},
		"template":      {map[string]any{"template": "../clock"}, "there is no such template"},
		"missing page":  {map[string]any{"html": "pages/none.html"}, "html"},
		"file name":     {map[string]any{"files": map[string]any{"../a.png": "a.png"}}, "must be a name with letters"},
		"missing file":  {map[string]any{"files": map[string]any{"a.png": "none.png"}}, "a.png"},
		"data":          {map[string]any{"data": "[1]"}, "data must be an object"},
		"blur":          {map[string]any{"blur": 99}, "blur"},
		"no browser":    {map[string]any{}, "MEDIA_BROWSER_URL"},
		"wrong browser": {map[string]any{"browser": "ftp://x"}, "MEDIA_BROWSER_URL must be"},
	} {
		t.Run(name, func(t *testing.T) {
			address, _ := test.input["browser"].(string)
			delete(test.input, "browser")
			if _, ok := test.input["output"]; !ok {
				test.input["output"] = "out.mp4"
			}
			assert.Contains(t, fail(t, media.Options{Files: newStore(t), BrowserURL: address}, media.AnimateFunctionID, test.input), test.want)
		})
	}
}

// hostedBrowser is a service that opens a browser for each connection. It answers to nothing but
// the first command, and goes away.
func hostedBrowser(t *testing.T, answer func(method string) string) (address string, methods func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			mu.Lock()
			seen = append(seen, m.Method)
			mu.Unlock()
			body := answer(m.Method)
			if body == "" {
				return
			}
			id, _ := json.Marshal(m.ID)
			if conn.Write(context.Background(), websocket.MessageText, []byte(`{"id":`+string(id)+`,`+body+`}`)) != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http") + "/browser?key=in-the-address", func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestAnimate_ClosesAHostedBrowser(t *testing.T) {
	requireFFmpeg(t)
	address, methods := hostedBrowser(t, func(method string) string {
		if method == "Target.createBrowserContext" {
			return `"error":{"message":"no more browsers today"}`
		}
		return `"result":{}`
	})
	input := map[string]any{"html": "<p>", "duration": 1, "output": "out.mp4"}

	text := fail(t, media.Options{Files: newStore(t), BrowserURL: address, BrowserToken: "secret"}, media.AnimateFunctionID, input)

	assert.Contains(t, text, "no more browsers today")
	assert.Equal(t, []string{"Target.createBrowserContext", "Browser.close"}, methods())
}

func TestAnimate_KeepsTheAddressOfTheBrowserSecret(t *testing.T) {
	requireFFmpeg(t)
	address, _ := hostedBrowser(t, func(string) string { return "" })
	input := map[string]any{"html": "<p>", "duration": 1, "output": "out.mp4"}

	refused := fail(t, media.Options{Files: newStore(t), BrowserURL: address, BrowserToken: "wrong"}, media.AnimateFunctionID, input)
	gone := fail(t, media.Options{Files: newStore(t), BrowserURL: address, BrowserToken: "secret"}, media.AnimateFunctionID, input)
	missing := fail(t, media.Options{Files: newStore(t), BrowserURL: "ws://127.0.0.1:1/browser?key=in-the-address"}, media.AnimateFunctionID, input)

	assert.Contains(t, refused, "it answered 401")
	assert.Contains(t, gone, "the browser closed the connection")
	assert.Contains(t, missing, "connect to the browser at 127.0.0.1:1")
	for _, text := range []string{refused, gone, missing} {
		assert.NotContains(t, text, "in-the-address")
		assert.NotContains(t, text, "secret")
	}
}

func TestAnimate_StopsWithTheWorkflow(t *testing.T) {
	address := startBrowser(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, media.New(media.Options{Files: newStore(t), BrowserURL: address}), media.AnimateFunctionID,
		map[string]any{"html": "<p>", "duration": 300, "output": "out.mp4"})
	time.Sleep(300 * time.Millisecond)
	cancel()

	select {
	case out := <-done:
		assert.Contains(t, out.Data["error"], "context canceled")
	case <-time.After(20 * time.Second):
		t.Fatal("it went on after the workflow was cancelled")
	}
}

func TestRender_CaptionsInAGoogleFont(t *testing.T) {
	requireFFmpeg(t)
	store, fonts := newStore(t, "blue.mp4"), &googleFonts{}
	input := func(font string) map[string]any {
		return map[string]any{
			"scenes": []any{"blue.mp4"}, "resolution": 240, "output": "v.mp4",
			"captions":     []any{map[string]any{"start": 0, "end": 1, "text": "IIIIII"}},
			"captionStyle": map[string]any{"position": "middle", "size": 20, "color": "#ffff00", "font": font},
		}
	}

	out := run(t, media.Options{Files: store, HTTPClient: fonts.client()}, media.RenderFunctionID, input("Brand Sans"))
	missing := fail(t, media.Options{Files: store, HTTPClient: fonts.client()}, media.RenderFunctionID, input("Nope"))

	require.NotContains(t, out.Data, "error")
	assert.True(t, hasYellow(t, local(t, store, "v.mp4"), 10))
	assert.Equal(t, []string{"fonts.googleapis.com/css?family=Brand Sans:700,400,300", "fonts.gstatic.com/s/brandsans/bold.ttf"}, fonts.asked()[:2])
	assert.NotContains(t, fonts.agents[0], "Chrome/")
	assert.Contains(t, missing, "captionStyle.font: google fonts has no such font")
}

func TestAnimate_StartsItsOwnBrowserInAWorker(t *testing.T) {
	program, store := findBrowser(t), newStore(t)
	t.Setenv("TMPDIR", t.TempDir())
	handler, err := media.NewWorker(t.Context(), media.Options{Files: store, BrowserPath: program, BrowserNoSandbox: true}, "secret")
	require.NoError(t, err)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	page := style + `<div style="width:100%"></div>`

	out := run(t, media.Options{WorkerURL: server.URL, WorkerToken: "secret"}, media.AnimateFunctionID,
		small(map[string]any{"html": page, "duration": 0.5, "output": "own.mp4"}))

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	exists, err := store.Exists(t.Context(), out.Data["file"].(string))
	require.NoError(t, err)
	assert.True(t, exists)
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	require.NoError(t, err)
	assert.Empty(t, left, "the folders of the browser and of the work are deleted")
}

func TestAnimate_SaysWhyItsBrowserDidNotStart(t *testing.T) {
	requireFFmpeg(t)
	input := small(map[string]any{"html": "<p>hi</p>", "duration": 0.5, "output": "own.mp4"})
	assert.Contains(t, fail(t, media.Options{Files: newStore(t), BrowserPath: "/nowhere/chromium"}, media.AnimateFunctionID, input), "MEDIA_BROWSER_PATH")

	broken := filepath.Join(t.TempDir(), "chromium")
	require.NoError(t, os.WriteFile(broken, []byte("#!/bin/sh\necho no usable sandbox >&2\nexit 1\n"), 0o700))
	assert.Contains(t, fail(t, media.Options{Files: newStore(t), BrowserPath: broken}, media.AnimateFunctionID, input), "no usable sandbox")
}

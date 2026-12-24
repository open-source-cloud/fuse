package browser_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare/browser"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	apiToken = "secret-token"
	pageURL  = "https://example.com/"
	basePath = "/accounts/acc1/browser-rendering/"
)

type request struct {
	method, path, query, token string
	body                       map[string]any
}

// fakeAPI answers every call with the same response and keeps the requests.
type fakeAPI struct {
	t           *testing.T
	status      int
	contentType string
	answer      string
	session     string
	requests    []request
	store       *files.Store
	pkg         *workflow.Package
}

func newFakeAPI(t *testing.T, answer string) *fakeAPI {
	f := &fakeAPI{t: t, status: http.StatusOK, contentType: "application/json", answer: answer, store: cloudtest.NewStore()}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.pkg = browser.New(f.store, browser.Options{Endpoint: server.URL})
	return f
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := request{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, token: r.Header.Get("Authorization")}
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		assert.NoError(f.t, json.Unmarshal(data, &req.body))
	}
	f.requests = append(f.requests, req)
	if f.session != "" {
		w.Header().Set("cf-browser-session-id", f.session)
	}
	w.Header().Set("Content-Type", f.contentType)
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.answer)
}

func (f *fakeAPI) run(fn string, input map[string]any) workflow.FunctionOutput {
	f.t.Helper()
	data := map[string]any{"accountId": "acc1", "apiToken": secrets.NewSecretValue(apiToken)}
	for k, v := range input {
		data[k] = v
	}
	return cloudtest.Run(f.t, f.pkg, fn, data)
}

func (f *fakeAPI) ok(fn string, input map[string]any) map[string]any {
	f.t.Helper()
	out := f.run(fn, input)
	require.Equal(f.t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

func (f *fakeAPI) fails(fn string, input map[string]any) string {
	f.t.Helper()
	out := f.run(fn, input)
	require.Equal(f.t, workflow.FunctionError, out.Status)
	data, err := json.Marshal(out.Data)
	require.NoError(f.t, err)
	return string(data)
}

func TestPageFunctions(t *testing.T) {
	tests := []struct {
		fn, path, answer string
		input            map[string]any
		body             map[string]any
		output           string
		want             any
	}{
		{fn: "content", path: "content", answer: `"<p>hi</p>"`, output: "html", want: "<p>hi</p>"},
		{fn: "markdown", path: "markdown", answer: `"# hi"`, output: "markdown", want: "# hi"},
		{
			fn: "links", path: "links", answer: `["https://a.example/"]`, output: "links", want: []any{"https://a.example/"},
			input: map[string]any{"visibleOnly": true, "excludeExternal": true},
			body:  map[string]any{"visibleLinksOnly": true, "excludeExternalLinks": true},
		},
		{
			fn: "scrape", path: "scrape", answer: `[{"selector":"h1","results":[]}]`, output: "elements",
			want:  []any{map[string]any{"selector": "h1", "results": []any{}}},
			input: map[string]any{"selectors": []any{"h1"}},
			body:  map[string]any{"elements": []any{map[string]any{"selector": "h1"}}},
		},
		{
			fn: "accessibility-tree", path: "accessibilityTree", answer: `{"role":"RootWebArea"}`, output: "tree",
			want: map[string]any{"role": "RootWebArea"},
		},
		{
			fn: "json", path: "json", answer: `{"name":"x"}`, output: "data", want: map[string]any{"name": "x"},
			input: map[string]any{
				"prompt": "the name", "schema": map[string]any{"type": "object"},
				"model": "openai/some-model", "modelKey": secrets.NewSecretValue("key"),
			},
			body: map[string]any{
				"prompt":          "the name",
				"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"type": "object"}},
				"custom_ai":       []any{map[string]any{"model": "openai/some-model", "authorization": "Bearer key"}},
			},
		},
		{
			fn: "snapshot", path: "snapshot", answer: `{"markdown":"# hi"}`, output: "snapshot",
			want:  map[string]any{"markdown": "# hi"},
			input: map[string]any{"formats": []any{"markdown"}},
			body:  map[string]any{"formats": []any{"markdown"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.fn, func(t *testing.T) {
			f := newFakeAPI(t, `{"success":true,"result":`+tt.answer+`}`)
			input := map[string]any{"url": pageURL}
			for k, v := range tt.input {
				input[k] = v
			}

			out := f.ok(tt.fn, input)

			assert.Equal(t, tt.want, out[tt.output])
			require.Len(t, f.requests, 1)
			assert.Equal(t, http.MethodPost, f.requests[0].method)
			assert.Equal(t, basePath+tt.path, f.requests[0].path)
			assert.Equal(t, "Bearer "+apiToken, f.requests[0].token)
			want := map[string]any{"url": pageURL}
			for k, v := range tt.body {
				want[k] = v
			}
			assert.Equal(t, want, f.requests[0].body)
		})
	}
}

func TestPageInputs(t *testing.T) {
	f := newFakeAPI(t, `{"success":true,"result":""}`)

	f.ok("content", map[string]any{
		"url": pageURL, "waitUntil": "networkidle0", "timeout": 5000, "waitForSelector": "#a", "waitForTimeout": "10",
		"userAgent": "ua", "viewport": map[string]any{"width": 800, "height": 600}, "cacheTtl": 0,
		"headers":  map[string]any{"X-Key": secrets.NewSecretValue("header-key")},
		"cookies":  []any{map[string]any{"name": "a", "value": "b"}},
		"username": "u", "password": secrets.NewSecretValue("pw"),
		"options": map[string]any{
			"bestAttempt": true, "userAgent": "loses",
			"gotoOptions": map[string]any{"referer": "https://r.example", "timeout": 1},
		},
	})

	assert.Equal(t, "cacheTTL=0", f.requests[0].query)
	assert.Equal(t, map[string]any{
		"url": pageURL, "bestAttempt": true, "userAgent": "ua",
		"gotoOptions":         map[string]any{"referer": "https://r.example", "timeout": 5000.0, "waitUntil": "networkidle0"},
		"waitForSelector":     map[string]any{"selector": "#a"},
		"waitForTimeout":      10.0,
		"viewport":            map[string]any{"width": 800.0, "height": 600.0},
		"setExtraHTTPHeaders": map[string]any{"X-Key": "header-key"},
		"cookies":             []any{map[string]any{"name": "a", "value": "b"}},
		"authenticate":        map[string]any{"username": "u", "password": "pw"},
	}, f.requests[0].body)
}

func TestFiles(t *testing.T) {
	t.Run("screenshot inline", func(t *testing.T) {
		f := newFakeAPI(t, "PNG")
		f.contentType = "image/png"

		out := f.ok("screenshot", map[string]any{"html": "<p>hi</p>", "fullPage": true, "type": "png", "selector": "p"})

		assert.Equal(t, map[string]any{"contentBase64": "UE5H", "contentType": "image/png", "size": 3}, out)
		assert.Equal(t, map[string]any{
			"html": "<p>hi</p>", "selector": "p", "screenshotOptions": map[string]any{"fullPage": true, "type": "png"},
		}, f.requests[0].body)
	})
	t.Run("pdf saved to a key", func(t *testing.T) {
		f := newFakeAPI(t, "%PDF-1.7")
		f.contentType = "application/pdf"

		out := f.ok("pdf", map[string]any{"url": pageURL, "format": "a4", "file": "out/a.pdf"})

		assert.Equal(t, map[string]any{"file": "out/a.pdf", "contentType": "application/pdf", "size": 8}, out)
		saved, err := f.store.Get(t.Context(), "out/a.pdf")
		require.NoError(t, err)
		assert.Equal(t, "%PDF-1.7", string(saved))
		assert.Equal(t, map[string]any{"format": "a4"}, f.requests[0].body["pdfOptions"])
	})
	t.Run("large result needs a key", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":"`+strings.Repeat("a", 1<<20+1)+`"}`)

		assert.Contains(t, f.fails("content", map[string]any{"url": pageURL}), "set file")

		out := f.ok("content", map[string]any{"url": pageURL, "file": "page.html"})
		assert.Equal(t, map[string]any{"file": "page.html", "size": 1<<20 + 1}, out)
	})
	t.Run("lists are saved as JSON", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":["https://a.example/"]}`)

		out := f.ok("links", map[string]any{"url": pageURL, "file": "links.json"})

		assert.Equal(t, 1, out["count"])
		saved, err := f.store.Get(t.Context(), "links.json")
		require.NoError(t, err)
		assert.JSONEq(t, `["https://a.example/"]`, string(saved))
	})
}

func TestScript(t *testing.T) {
	t.Run("returns the value and closes the browser", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":{"a":1}}`)
		f.session = "sess-1"

		out := f.ok("script", map[string]any{"code": "async () => ({ a: 1 })", "timeout": 1000})

		assert.Equal(t, map[string]any{"a": 1.0}, out["result"])
		require.Len(t, f.requests, 2)
		assert.Equal(t, basePath+"script", f.requests[0].path)
		assert.Equal(t, "keep_alive=10000", f.requests[0].query)
		assert.Equal(t, map[string]any{"code": "async () => ({ a: 1 })", "library": "playwright", "timeout": 1000.0}, f.requests[0].body)
		assert.Equal(t, http.MethodDelete, f.requests[1].method)
		assert.Equal(t, basePath+"devtools/browser/sess-1", f.requests[1].path)
		assert.Equal(t, "Bearer "+apiToken, f.requests[1].token)
	})
	t.Run("closes the browser of a script that failed", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":false,"errors":[{"code":7,"message":"boom"}]}`)
		f.status, f.session = http.StatusUnprocessableEntity, "sess-1"

		assert.Contains(t, f.fails("script", map[string]any{"code": "x"}), "boom")
		require.Len(t, f.requests, 2)
		assert.Equal(t, http.MethodDelete, f.requests[1].method)
	})
	t.Run("returns bytes", func(t *testing.T) {
		f := newFakeAPI(t, "PNG")
		f.contentType = "application/octet-stream"

		assert.Equal(t, "UE5H", f.ok("script", map[string]any{"code": "x"})["contentBase64"])
	})
}

func TestCrawl(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":"job-1"}`)

		out := f.ok("crawl-start", map[string]any{"url": pageURL, "limit": 5, "render": false, "formats": []any{"markdown"}})

		assert.Equal(t, map[string]any{"jobId": "job-1"}, out)
		assert.Equal(t, map[string]any{"url": pageURL, "limit": 5.0, "render": false, "formats": []any{"markdown"}}, f.requests[0].body)
	})
	t.Run("get", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":{"status":"running","total":3,"finished":1,"cursor":1000000,"records":[{"url":"u"}]}}`)

		out := f.ok("crawl-get", map[string]any{"jobId": "job-1", "limit": 1, "cursor": "5"})

		assert.Equal(t, basePath+"crawl/job-1", f.requests[0].path)
		assert.Equal(t, "cursor=5&limit=1", f.requests[0].query)
		assert.Equal(t, true, out["running"])
		assert.Equal(t, "1000000", out["cursor"])
		assert.Equal(t, []any{map[string]any{"url": "u"}}, out["records"])
	})
	t.Run("cancel", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":true,"result":{"job_id":"job-1","message":"ok"}}`)

		assert.Equal(t, map[string]any{"cancelled": true}, f.ok("crawl-cancel", map[string]any{"jobId": "job-1"}))
		assert.Equal(t, http.MethodDelete, f.requests[0].method)
	})
}

func TestErrors(t *testing.T) {
	t.Run("from Cloudflare, without the token", func(t *testing.T) {
		f := newFakeAPI(t, `{"success":false,"errors":[{"code":10000,"message":"bad token `+apiToken+`"}]}`)
		f.status = http.StatusUnauthorized

		msg := f.fails("content", map[string]any{"url": pageURL})

		assert.Contains(t, msg, "status 401: bad token [token] (code 10000)")
		assert.NotContains(t, msg, apiToken)
	})
	t.Run("redirects are not followed", func(t *testing.T) {
		f := newFakeAPI(t, "")
		f.status = http.StatusFound

		assert.Contains(t, f.fails("content", map[string]any{"url": pageURL}), "status 302")
	})
	t.Run("not JSON", func(t *testing.T) {
		assert.Contains(t, newFakeAPI(t, "<html>").fails("content", map[string]any{"url": pageURL}), "unexpected answer")
	})

	goTo := map[string]any{"action": "goto", "url": pageURL}
	inputs := []struct {
		name, fn string
		input    map[string]any
		want     string
	}{
		{"no token", "content", map[string]any{"apiToken": "", "url": pageURL}, "apiToken are required"},
		{"account with a path", "content", map[string]any{"accountId": "a/../b", "url": pageURL}, "not a valid id"},
		{"no page", "content", nil, "set url or html"},
		{"both", "content", map[string]any{"url": pageURL, "html": "x"}, "set url or html"},
		{"file address", "content", map[string]any{"url": "file:///etc/passwd"}, "http or https"},
		{"bad number", "content", map[string]any{"url": pageURL, "timeout": "soon"}, "timeout must be a number"},
		{"no selectors", "scrape", map[string]any{"url": pageURL}, "selectors is required"},
		{"no prompt", "json", map[string]any{"url": pageURL}, "prompt or schema"},
		{"no code", "script", nil, "code is required"},
		{"long script", "script", map[string]any{"code": "x", "timeout": 120001}, "at most 120000"},
		{"no steps", "run", nil, "steps must not be empty"},
		{"file step", "run", map[string]any{"steps": []any{map[string]any{"action": "goto", "url": "file:///x"}}}, "http or https"},
		{"bad viewport", "run", map[string]any{"steps": []any{goTo}, "viewport": map[string]any{"width": 1}}, "viewport must be"},
		{"no job", "crawl-get", nil, "jobId is required"},
		{"job with a path", "crawl-cancel", map[string]any{"jobId": "../x"}, "not a valid id"},
	}
	for _, tt := range inputs {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t, "")

			assert.Contains(t, f.fails(tt.fn, tt.input), tt.want)
			assert.Empty(t, f.requests)
		})
	}
}

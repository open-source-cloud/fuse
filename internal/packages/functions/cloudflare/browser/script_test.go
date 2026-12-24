//go:build browser

// The steps function sends Playwright code to Cloudflare. This test runs that code the way
// Cloudflare does, with Playwright for Node and a local Chromium.
package browser_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare/browser"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const runner = `
const { chromium } = require(process.argv[1]);
let code = "";
process.stdin.on("data", (d) => (code += d)).on("end", async () => {
  const browser = await chromium.launch({ executablePath: process.argv[2] || undefined, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext();
    const page = await context.newPage();
    const result = await eval("(" + code + ")")({ page, context, browser });
    console.log(JSON.stringify({ success: true, result }));
  } catch (err) {
    console.log(JSON.stringify({ success: false, errors: [{ code: 1, message: err.message }] }));
  } finally {
    await browser.close();
  }
});`

const testPage = `<!doctype html><title>Shop</title><h1>Items</h1>
<input id="q"><button onclick="setTimeout(() => { const p = document.createElement('p'); p.id = 'out';
p.textContent = 'found ' + document.querySelector('#q').value + ' ' + navigator.userAgent + ' ' + innerWidth;
document.body.append(p) }, 50)">Go</button>
<ul><li><b>A</b><a href="/a">x</a></li><li><b>B</b></li></ul>`

// newRunner is a fake API that runs each script in a local browser.
func newRunner(t *testing.T) *workflow.Package {
	driver := os.Getenv("PLAYWRIGHT_DRIVER_PATH")
	if driver == "" {
		t.Skip("PLAYWRIGHT_DRIVER_PATH is not set")
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Code string }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		//nolint:gosec // the test's own Playwright driver
		cmd := exec.CommandContext(r.Context(), filepath.Join(driver, "node"), "-e", runner,
			filepath.Join(driver, "package"), os.Getenv("BROWSER_EXECUTABLE_PATH"))
		in, err := cmd.StdinPipe()
		assert.NoError(t, err)
		go func() {
			_, _ = io.WriteString(in, body.Code)
			_ = in.Close()
		}()
		out, err := cmd.Output()
		assert.NoError(t, err)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(api.Close)
	return browser.New(nil, browser.Options{Endpoint: api.URL})
}

func TestRunSteps(t *testing.T) {
	pkg := newRunner(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, testPage)
	}))
	t.Cleanup(site.Close)
	run := func(steps []any, more map[string]any) workflow.FunctionOutput {
		input := map[string]any{"accountId": "acc1", "apiToken": apiToken, "steps": steps}
		for k, v := range more {
			input[k] = v
		}
		return cloudtest.Run(t, pkg, "run", input)
	}

	t.Run("every action", func(t *testing.T) {
		tricky := "it's \"quoted\" `${1}` </script>\u2028 é"
		out := run([]any{
			map[string]any{"action": "goto", "url": site.URL},
			map[string]any{"action": "fill", "selector": "#q", "value": secrets.NewSecretValue(tricky)},
			map[string]any{"action": "press", "selector": "#q", "key": "End"},
			map[string]any{"action": "click", "selector": "button"},
			map[string]any{"action": "waitFor", "selector": "#out"},
			map[string]any{"action": "text", "selector": "#out"},
			map[string]any{"action": "html", "selector": "h1"},
			map[string]any{"action": "html", "name": "page"},
			map[string]any{"action": "extract", "selector": "li", "name": "items", "fields": map[string]any{"name": "b", "link": "a@href"}},
			map[string]any{"action": "extract", "name": "one", "fields": map[string]any{"title": "h1"}},
			map[string]any{"action": "screenshot", "fullPage": true},
		}, map[string]any{"userAgent": "fuse-test", "viewport": map[string]any{"width": 700, "height": 500}})

		require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
		assert.Equal(t, "Shop", out.Data["title"])
		assert.Equal(t, site.URL+"/", out.Data["url"])
		results, ok := out.Data["results"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, results["text"], "found it's \"quoted\" `${1}` </script>")
		assert.Contains(t, results["text"], "é fuse-test 700")
		assert.Equal(t, "<h1>Items</h1>", results["html"])
		assert.Contains(t, results["page"], "<title>Shop</title>")
		assert.Equal(t, []any{
			map[string]any{"name": "A", "link": "/a"}, map[string]any{"name": "B", "link": nil},
		}, results["items"])
		assert.Equal(t, map[string]any{"title": "Items"}, results["one"])
		image, _ := results["screenshot"].(string)
		png, err := base64.StdEncoding.DecodeString(image)
		require.NoError(t, err)
		assert.Equal(t, "\x89PNG", string(png[:4]))
	})
	t.Run("an error names its step", func(t *testing.T) {
		out := run([]any{
			map[string]any{"action": "goto", "url": site.URL},
			map[string]any{"action": "click", "selector": "#missing"},
		}, map[string]any{"stepTimeout": 200})

		require.Equal(t, workflow.FunctionError, out.Status)
		data, err := json.Marshal(out.Data)
		require.NoError(t, err)
		assert.Contains(t, string(data), "step 1 (click)")
	})
}

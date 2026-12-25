# Browser worker

`fuse-browser` runs Chromium through Playwright and serves the `browser/playwright` package to a
FUSE engine over HTTP ([ADR-0037](../../docs/adr/0037-package-workers-over-http.md)). The engine
image stays small; scale the worker on its own.

## Run

```bash
docker build -f deploy/browser-worker/Dockerfile -t fuse-browser:dev .
docker run -p 9100:9100 \
  -e FUSE_URL=http://fuse:9090 \
  -e FUSE_API_KEY=fuse_... \
  -e BROWSER_WORKER_PUBLIC_URL=http://browser-worker:9100 \
  -e BROWSER_WORKER_TOKEN=change-me \
  fuse-browser:dev
```

On start the worker registers the package with the engine (`PUT /v1/packages/browser/playwright`,
retrying until the engine answers), pointing it at `BROWSER_WORKER_PUBLIC_URL`. The package id is
not under `fuse/` because that namespace is reserved for packages built into the engine.

On the engine, set `PACKAGE_WORKERS_TOKEN` to the same value as `BROWSER_WORKER_TOKEN`, and
`PACKAGE_WORKERS_ALLOWED_HOSTS` to the worker's host and port (`browser-worker:9100` in the
example above). The engine refuses to start with a token and no allowed hosts, does not follow
redirects from the worker, and cuts a failed worker answer to 4 KB.

```bash
PACKAGE_WORKERS_TOKEN=change-me
PACKAGE_WORKERS_ALLOWED_HOSTS=browser-worker:9100
```

| Variable | Default | Meaning |
| --- | --- | --- |
| `BROWSER_WORKER_PORT` | `9100` | Listen port. |
| `BROWSER_WORKER_PUBLIC_URL` | `http://localhost:9100` | URL the engine uses to reach the worker. |
| `BROWSER_WORKER_TOKEN` | empty | Bearer token the engine must send. Required: the worker does not start without it. |
| `BROWSER_WORKER_INSECURE_NO_TOKEN` | `false` | Start without a token anyway. Local development only. |
| `FUSE_URL` | empty | Engine URL for registration. Empty skips registration. |
| `FUSE_API_KEY` | empty | API key with the write scope, when the engine has API keys on. |
| `BROWSER_POOL_SIZE` | `2` | Sessions at once. Each one is a Chromium context (about 50 to 150 MB). |
| `BROWSER_RUN_TIMEOUT` | `2m` | Longest call, waiting for a free session included. Keep it below the engine's `PACKAGE_WORKERS_TIMEOUT`. |
| `BROWSER_STEP_TIMEOUT` | `15s` | Longest wait for one step (navigation, an element). |
| `BROWSER_BLOCK_PRIVATE_NETWORKS` | `true` | Keep the browser off private networks (see below). |
| `BROWSER_CDP_URL` | empty | DevTools address of a browser that runs elsewhere. Empty starts a local Chromium (see below). |
| `BROWSER_CDP_TOKEN` | empty | Bearer token sent to `BROWSER_CDP_URL`. |

## Remote browser (Cloudflare Browser Run)

The worker can drive a browser that runs somewhere else, through the Chrome DevTools Protocol,
instead of starting Chromium. For [Cloudflare Browser Run](https://developers.cloudflare.com/browser-run/cdp/)
create an API token with the permission `Browser Rendering - Edit` and set:

```bash
BROWSER_CDP_URL="wss://api.cloudflare.com/client/v4/accounts/<account id>/browser-run/devtools/browser?keep_alive=60000"
BROWSER_CDP_TOKEN=<api token>
```

The functions and steps are the same. Without a worker, the engine's own
[Cloudflare Browser Run package](../../docs/packages/cloudflare-browser.md) runs the same steps. What
changes in the worker:

- Each call opens a remote browser of its own and closes it at the end. Nothing starts, and
  nothing is charged, while no call is running. `BROWSER_POOL_SIZE` is still the number of calls at
  once, so keep it within the browsers your Cloudflare plan allows at the same time.
- `keep_alive` is how long, in milliseconds, Cloudflare waits on an idle browser. Keep it above
  `BROWSER_STEP_TIMEOUT`.
- Pages are requested from the service's network, not from the worker. Cloudflare identifies this
  traffic as a bot and does not let you choose the country it leaves from over this address.
- The check on `goto` steps and page requests still runs. The forward proxy described below does
  not, because the worker makes no page connection: redirects and DNS names are resolved on the
  remote side. That side must not reach your private networks.
- Any other service or Chromium that accepts Playwright's `connectOverCDP` works too. Use `wss` or
  `https` outside a private network, because the token travels with the request.

## Private networks

With `BROWSER_BLOCK_PRIVATE_NETWORKS=true` (the default) and a local Chromium, the worker starts a
small forward proxy on a random loopback port and launches Chromium with every connection going
through it, loopback included. The proxy dials only public addresses, and it checks the address the
socket really connects to, after name resolution. So redirect hops, DNS rebinding, websockets and
requests started by scripts are all covered by the same rule.

Blocked: loopback, private (RFC 1918 and `fc00::/7`), link-local (`169.254.0.0/16`, cloud
metadata included), shared (`100.64.0.0/10`), `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`,
reserved and multicast ranges, and the NAT64 prefixes `64:ff9b::/96` and `64:ff9b:1::/48`.
`goto` steps and page requests are also checked before they start, to give a clear error.

WebRTC is limited to proxied connections, downloads are refused and service workers are
blocked. Error logs keep only scheme, host and path of URLs, since query strings can carry
tokens. Running the worker in a network that cannot reach internal services is still a good
second layer.

## Functions

`browser/playwright/run` runs a list of steps in one fresh session (own cookies and storage), then
closes it. The first step is `goto`.

| Action | Fields | Result |
| --- | --- | --- |
| `goto` | `url` | |
| `click`, `waitFor` | `selector` | |
| `fill` | `selector`, `value` | |
| `press` | `selector`, `key` | |
| `text` | `selector` (optional) | Visible text of the element or page. |
| `html` | `selector` (optional) | Outer HTML of the element, or the page. |
| `extract` | `fields` (`{"name": "css"}` or `"css@attribute"`), `selector` (rows, optional) | A list of objects, one per row; one object without `selector`. |
| `screenshot` | `fullPage`, `file` (both optional) | With `file`, the engine saves the PNG in its object store under that key and the value is `{file, contentType, size}`. Without it, the PNG as base64. |

Reading steps store their value under `name` (default: the action) in `results`. The output is
`{url, title, results}`. A run takes at most 50 steps, and an answer larger than 15 MB (for
example many full page screenshots) fails the call instead of reaching the engine's 16 MB limit. That includes screenshots with a
`file`, which travel in the same answer. An AI agent that uses `run` as a tool cannot give a `file`.

```json
{
  "source": "schema",
  "mapTo": "steps",
  "value": [
    { "action": "goto", "url": "https://news.ycombinator.com" },
    { "action": "extract", "selector": ".athing", "fields": { "title": ".titleline > a", "link": ".titleline > a@href" }, "name": "stories" }
  ]
}
```

`browser/playwright/page_text` opens one URL and returns `{url, title, text, truncated}`. It is the
simple choice for AI agents, which can use both functions as tools.

Selectors in `click`, `fill`, `press`, `waitFor`, `text` and `html` are Playwright selectors
(CSS, `text=...`, and so on); `extract` uses CSS selectors.

## Local development

Without Docker, install the driver and Chromium once with
`go run github.com/mxschmitt/playwright-go/cmd/playwright@v0.6401.0 install --with-deps chromium`,
then `make build-browser && BROWSER_WORKER_INSECURE_NO_TOKEN=true ./bin/fuse-browser` (or set a
token). The Chromium tests run with
`go test -tags browser ./internal/browser/playwright/`.

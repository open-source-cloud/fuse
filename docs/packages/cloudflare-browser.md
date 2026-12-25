# Cloudflare Browser Run

Package id: `fuse/pkg/cloudflare/browser`

Opens web pages in browsers that Cloudflare hosts
([Browser Run](https://developers.cloudflare.com/browser-run/)). It needs no worker and no Chromium,
so it runs wherever the engine runs. To use a browser of your own, see the
[browser worker](../../deploy/browser-worker/README.md), which can also drive Browser Run.

## Functions

| Function | Inputs | Output |
| --- | --- | --- |
| `run` | `steps`, `userAgent`, `viewport`, `stepTimeout`, `timeout` | `url`, `title`, `results` |
| `script` | `code`, `timeout` | `result`, or `contentBase64` and `contentType` when the script returns bytes |
| `content` | page inputs | `html`, after the page's scripts ran |
| `markdown` | page inputs | `markdown` |
| `links` | page inputs, `visibleOnly`, `excludeExternal` | `links`, `count` |
| `scrape` | page inputs, `selectors` | `elements` (`selector`, `results`), `count` |
| `accessibility-tree` | page inputs | `tree` |
| `json` | page inputs, `prompt`, `schema`, `model`, `modelKey` | `data`, read by an AI model |
| `snapshot` | page inputs, `formats` | `snapshot`, one field for each format from one visit |
| `screenshot` | page inputs, `fullPage`, `selector`, `type`, `quality` | `contentBase64`, `contentType` |
| `pdf` | page inputs, `format`, `landscape`, `printBackground`, `margin` | `contentBase64`, `contentType` |
| `crawl-start` | `url`, `limit`, `depth`, `formats`, `render`, `source`, `options` | `jobId` |
| `crawl-get` | `jobId`, `limit`, `cursor`, `status` | `status`, `running`, `records`, `count`, `cursor`, `total`, `finished`, `browserSecondsUsed` |
| `crawl-cancel` | `jobId` | `cancelled` |

Page inputs: `url` or `html`, `waitUntil`, `waitForSelector`, `waitForTimeout`, `timeout`,
`userAgent`, `viewport`, `headers`, `cookies`, `username`, `password`, `cacheTtl` and `options`.
`options` takes any other field of the Cloudflare API, such as
`{"rejectResourceTypes": ["image"]}`. Times are in milliseconds, except `cacheTtl`, in seconds.

Every function that returns data also takes `file`, an object store key (see
[Files](sheet.md#files)). The result is then saved there and the output has `file` and `size`
instead. Without it a result can have up to 1 MiB. Screenshots and long pages usually need it.

Cloudflare answers a repeated page call from its cache for 5 seconds. Set `cacheTtl` to `0` to
always open the page.

## Steps

`run` takes the same list as the browser worker: `goto`, `click`, `fill`, `press`, `waitFor`,
`text`, `html`, `extract` and `screenshot`, up to 50 steps, starting with `goto`.

```json
[
  {"action": "goto", "url": "https://news.ycombinator.com"},
  {"action": "extract", "selector": ".athing", "name": "stories",
   "fields": {"title": ".titleline > a", "link": ".titleline > a@href"}}
]
```

For what steps cannot do, `script` runs Playwright code. It gets `page`, `context` and `browser`,
and what it returns is the result:

```js
async ({ page }) => {
  await page.goto("https://example.com");
  return { title: await page.title() };
}
```

Do not build `code` from data you do not trust. Use `run`, where values are never code.

Steps and scripts have 60 seconds, or up to 120 with `timeout`. The browser is closed after each
call, so a sign-in does not carry over to the next node.

## Crawl

A crawl runs at Cloudflare after `crawl-start` returns. Wait with `system/sleep`, call `crawl-get`,
and repeat while `running` is true. When `cursor` is not empty there are more pages to get with it.

## Credentials

Map both from a credential (ADR-0031) on the edge, never as literals:

```json
[
  {"source": "credential", "variable": "cloudflare.accountId", "mapTo": "accountId"},
  {"source": "credential", "variable": "cloudflare.apiToken", "mapTo": "apiToken"}
]
```

The API token needs the permission `Browser Rendering - Edit`.

## Limits

- Cloudflare charges for browser time over what the plan includes, and limits how many browsers run
  at once. `json` also uses Workers AI, unless `model` and `modelKey` name another provider.
- Cloudflare identifies the browser as a bot, whatever `userAgent` says, and does not promise a
  country. A site that blocks bots or foreign addresses can refuse it.
- A call has two and a half minutes.

## AI agents

No function here is offered to `ai/agent` as a tool, because each one takes an API token as input.
Use them as workflow nodes.

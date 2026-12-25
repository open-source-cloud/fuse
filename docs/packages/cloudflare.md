# Cloudflare

Package id: `fuse/pkg/cloudflare/...`

One package per Cloudflare product. They all take the same credential and call Cloudflare's REST
API ([ADR-0054](../adr/0054-cloudflare-over-its-rest-api.md)).

| Package | Functions |
| --- | --- |
| `r2` | `get`, `put`, `list`, `signed-url`, `delete` |
| `d1` | `query`, `batch` |
| `kv` | `get`, `put`, `delete`, `list` |
| `queues` | `send`, `send-batch`, `pull`, `ack` |
| `vectorize` | `insert`, `upsert`, `query`, `get`, `delete` |
| `ai` (Workers AI) | `run`, `embed`, `to-markdown`, `web-search` |
| `ai-search` | `search`, `chat`, `upload`, `delete-item` |
| `agent-memory` | `remember`, `ingest`, `recall`, `list`, `forget` |
| `images` | `upload`, `direct-upload`, `get`, `download`, `list`, `delete` |
| `stream` | `upload-from-url`, `direct-upload`, `get`, `list`, `delete` |
| `dns` | `list`, `create`, `update`, `delete` |
| `cache` | `purge` |
| `turnstile` | `verify` |
| `url-scanner` | `scan`, `result`, `screenshot`, `search` |
| `workflows` (Cloudflare Workflows) | `start`, `status`, `send-event`, `set-status` |
| `pipelines` | `send` |
| `k2` | `send` |
| `basin-sql` | `query` |
| `analytics` | `sql` (Workers Analytics Engine), `graphql` |
| `flagship` (feature flags) | `evaluate` |
| `api` | `request`, for everything else |

`GET /v1/packages` lists every input and output. To send e-mail through Cloudflare, use the
[email package](email.md). To call a Worker, use the [http package](http.md) with its address.

## Credentials

Map them from a credential (ADR-0031) on the edge, never as literals:

```json
{"source": "credential", "variable": "cloudflare.apiToken", "mapTo": "apiToken"}
```

- `accountId`: the account id. `dns` and `cache` work on a zone and take `zoneId` instead.
- `apiToken`: an API token. Give it only the permissions the workflow needs, such as "D1 Edit" or
  "Workers AI Read". A global API key does not work.
- `turnstile/verify` takes the widget's `secretKey` and no API token.

`r2` uses R2's S3 API. It gets the S3 keys from `apiToken`, which needs R2 permission. To use the
keys the R2 page shows, set `accessKeyId` and `secretAccessKey` instead. Set `jurisdiction` (`eu`,
`us` or `fedramp`) for a bucket that was created with one.

## Files

Functions that return a file (`r2/get`, `kv/get`, `images/download`, `url-scanner/screenshot`)
save it under the object store key in `file`. Without `file` they return `content` or
`contentBase64`, up to 1 MiB. Functions that send one take `file`, `content` or `contentBase64`.
`r2` has the inputs, outputs and limits of the other [storage packages](cloud.md#storage).

`ai/run` also takes `file`, for a model that answers with an image or audio. To give a model a
file, set `inputFile` and the name of the model's input in `inputFileField`. The file is sent as
base64, so the model must accept that.

## Notes by product

- **kv**: `get` returns `found: false` for a key that does not exist. A new value can take a minute
  to show everywhere.
- **queues**: `pull` needs an HTTP pull consumer on the queue. A message comes back later unless
  `ack` gets its lease id in time. JSON bodies come decoded.
- **vectorize**: a write returns before it is applied. Expect a few seconds before `query` sees it.
- **images** and **stream**: `direct-upload` returns a one-time URL that a browser or an app can
  send a file to without the token. `stream` has no upload from the object store: use a signed URL
  from `r2` with `upload-from-url`.
- **cache**: `purge` takes exactly one of `urls`, `tags`, `hosts`, `prefixes` or `everything`.
- **turnstile**: a refused visitor is `valid: false`. A wrong secret fails the node.
- **url-scanner**: scans are `Unlisted` by default. Cloudflare's own default publishes them.
  `result` has `ready: false` while the scan runs, and also for an id that does not exist.
- **workflows**: set `instanceId` in `start`, so that a node that runs again does not start a second
  instance.
- **pipelines**, **k2**: `streamId` is the first part of the stream's endpoint. K2 is in beta.
- **d1**: `sql` of `query` must be written in the workflow, and values go in `params`, so that data
  never becomes part of the statement. In `batch`, give each statement its values in `params` too.
- **basin-sql**: `response` is Cloudflare's answer as it comes, because its fields are not
  documented.
- **analytics**: `sql` asks for JSON when the query has no `FORMAT`. This and `basin-sql` take no
  parameters, so do not build their text from data you do not trust.

## Everything else

`api/request` calls any address of the [Cloudflare API](https://developers.cloudflare.com/api/):

```json
{"path": "/accounts/{accountId}/pages/projects", "method": "GET", "query": {"per_page": 10}}
```

It returns `result` and `resultInfo` (paging). `{accountId}` is filled in from the input. The path
cannot leave the API, so the token goes nowhere else. `file` saves the answer to the object store.

## Limits

A call has the time of `CLOUD_TIMEOUT` (2 minutes). A JSON answer can have up to 10 MiB, and a file
up to `FILES_MAX_SIZE_MB`, or `CLOUD_MAX_OBJECT_BYTES` in `r2`. A failed call has Cloudflare's code
and message in the error. Cloudflare allows 1,200 API calls per user in 5 minutes. `r2` uses only
one of them per token, to read its id.

## AI agents

No function here is offered to `ai/agent` as a tool, because each one takes a token or a secret as
input. Use them as workflow nodes.

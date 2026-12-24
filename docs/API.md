# FUSE Workflow Engine API

REST API for managing workflow schemas, packages, and executions. All endpoints use JSON unless noted.

**Base URL (local):** `http://localhost:9090` — replace host/port in production.

**Go SDK:** [`pkg/fuse`](../pkg/fuse) wraps every endpoint below for Go applications, with no
dependencies outside the standard library ([ADR-0038](adr/0038-go-sdk-over-the-http-api.md)):

```go
import "github.com/open-source-cloud/fuse/pkg/fuse"

client, err := fuse.NewClient("http://localhost:9090", fuse.WithAPIKey(os.Getenv("FUSE_API_KEY")))
if err != nil {
	return err
}
run, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: "my-workflow"})
if err != nil {
	return err
}
status, err := client.WaitForWorkflow(ctx, run.WorkflowID, time.Second)
```

**OpenAPI:** With the server running, use Swagger UI at `/docs` (see [docs/README.md](README.md)).

---

## Authentication

When the server runs with `API_AUTH_ENABLED=true`, every `/v1` route needs an API key
([ADR-0034](adr/0034-api-keys-for-the-http-api.md)):

```
Authorization: Bearer fuse_<id>_<secret>
```

Open routes: `/health`, `/healthz`, `/readyz`, `/metrics` (absent with `METRICS_ENDPOINT_ENABLED=false`), `/docs`, and webhooks under
`/v1/hooks/` (they verify their own HMAC signature).

| Scope | Allows |
| ----- | ------ |
| `read` | `GET` and `HEAD` requests |
| `write` | Every other request (trigger, upsert, results, resolve). Implies `read` |
| `admin` | Managing keys under `/v1/api-keys`. Implies `write` |

Create the first key with the CLI against the engine's database, or with the static
`API_AUTH_ADMIN_KEY` (at least 32 characters):

```bash
fuse api-keys create uranus-cloud --scopes read,write --expires-in 2160h
fuse api-keys list
fuse api-keys revoke <id>
```

Or over HTTP with an admin key: `POST /v1/api-keys` with `{"name": "...", "scopes": ["read"]}`
(the response holds the plaintext `key`, shown once), `GET /v1/api-keys`,
`GET /v1/api-keys/{id}` and `DELETE /v1/api-keys/{id}` (revoke).

To rotate a key without downtime: create the new key, switch the caller to it, then
revoke the old one.

With `API_AUTH_ENABLED=false` (the default, meant for local development) no key is checked.

---

## MCP server

The engine serves an [MCP](https://modelcontextprotocol.io) server at `POST /mcp` (streamable
HTTP, stateless, so any replica can answer). Turn it off with `MCP_ENABLED=false`.

Connecting needs a key with the `read` scope. Each tool runs the matching REST call with the
same key, so a tool that changes something (`upsert_schema`, `trigger_workflow`,
`resolve_awakeable`, `upsert_data_model`, `create_data_model_from_sql`) needs `write`, and errors come back with the same codes as the REST API.

When the engine runs without API keys, `/mcp` answers `403` to a request that arrives on loopback with
a public host name, which protects a local engine from web pages. So behind a reverse proxy on the
same machine, turn the keys on.

| Tool | REST call |
| --- | --- |
| `list_schemas` | `GET /v1/schemas` |
| `get_schema` | `GET /v1/schemas/{schemaID}` |
| `validate_schema` | `POST /v1/schemas/{schemaID}/validate` |
| `upsert_schema` | `PUT /v1/schemas/{schemaID}` |
| `trigger_workflow` | `POST /v1/workflows/trigger` |
| `get_workflow` | `GET /v1/workflows/{workflowID}` |
| `get_workflow_trace` | `GET /v1/workflows/{workflowID}/trace` |
| `list_packages` | `GET /v1/packages` |
| `get_package` | `GET /v1/packages/{packageID}` |
| `list_data_models` | `GET /v1/data-models` |
| `get_data_model` | `GET /v1/data-models/{model}` |
| `upsert_data_model` | `PUT /v1/data-models/{model}` |
| `create_data_model_from_sql` | `POST /v1/data-models/{model}/from-sql` |
| `list_awakeables` | `GET /v1/workflows/{workflowID}/awakeables` |
| `resolve_awakeable` | `POST /v1/awakeables/{awakeableID}/resolve` |

---

## Publish a workflow as an agent (A2A)

Other agents can call a workflow over the [Agent2Agent](https://a2a-protocol.org) protocol. A workflow is
only published when its schema says so:

```json
{
  "id": "quotes",
  "name": "Quotes",
  "nodes": [],
  "edges": [],
  "a2a": {
    "enabled": true,
    "description": "Gives a price for a list of products",
    "output": "answer.text",
    "questions": [{ "node": "ask-year", "prompt": "Which year is this for?" }]
  }
}
```

| Field | Notes |
| --- | --- |
| `enabled` | `true` publishes the workflow. Off without it |
| `description` | Required. Tells other agents what this one does |
| `output` | What the caller gets, `node` or `node.field`. Without it, the whole output of the nodes with nothing after them |
| `questions` | The `system/wait` nodes that the caller answers, and the question it sees |
| `environment` | Where the executions run. Without it, the engine's default |

The agent is at `/a2a/{schemaID}` and its card at `/a2a/{schemaID}/.well-known/agent-card.json`. With
`API_AUTH_ENABLED=true` both need a key: `read` for the card and for reading a task, `write` to send a
message or cancel. **Turn the keys on before publishing on the internet.** The same key also works on the
REST API, so give it only to callers you would let use that.

A message starts an execution, and the task id is the workflow id. The trigger input is:

| Field | Value |
| --- | --- |
| `message` | The text of the message |
| `data` | The structured parts of the message, as one object |
| `contextId` | The conversation. Generated when the caller sends none |
| `messageId` | The id of the message. The same id sent again does not run the workflow twice |

The answer comes when the execution ends or needs an answer, or after `A2A_MAX_WAIT` with the task still
`working`. The caller then reads the task again until it ends. A wait that is not in `questions`, a timer and
a human approval all show as `working`. The answer to a question is the output of the wait node, for example
`ask-year.data.message`.

A failed task does not say why. The reason is in the execution's trace.

Files, streaming, push notifications and the list of tasks are not supported. Clients of protocol 1.0 and 0.3
both work.

| Variable | Default | Notes |
| --- | --- | --- |
| `A2A_ENABLED` | `true` | `false` turns off every published agent |
| `A2A_MAX_WAIT` | `15s` | Keep it under the time after which a proxy in front cuts requests |
| `PUBLIC_URL` | empty | The address in the agent card. Without it, the address of the request |

Example client config (Claude Code, Cursor and others use the same shape):

```json
{
  "mcpServers": {
    "fuse": {
      "type": "http",
      "url": "https://fuse.example.com/mcp",
      "headers": { "Authorization": "Bearer fuse_..." }
    }
  }
}
```

---

## Chat with an agent

People and apps can talk to the agent of a workflow, and read the answer while it is written. The API
speaks [AG-UI](https://docs.ag-ui.com), so chat interfaces that know it, such as CopilotKit, can use it.
A workflow is only served when its schema says so, and its agent needs to remember the conversation:

```json
{
  "id": "support",
  "name": "Support",
  "chat": { "enabled": true },
  "nodes": [
    { "id": "start", "function": "fuse/pkg/debug/nil" },
    { "id": "agent", "function": "fuse/pkg/ai/agent" }
  ],
  "edges": [
    {
      "id": "e1", "from": "start", "to": "agent",
      "input": [
        { "source": "flow", "variable": "start.message", "mapTo": "input" },
        { "source": "flow", "variable": "start.contextId", "mapTo": "conversation" },
        { "source": "schema", "value": ["fuse/pkg/logic/sum"], "mapTo": "allowedTools" }
      ]
    }
  ]
}
```

| Field of `chat` | Notes |
| --- | --- |
| `enabled` | `true` serves the workflow. Off without it |
| `showTools` | `true` also gives the caller the tool calls, with their arguments and results. Off without it, because they may hold internal data |
| `environment` | Where the executions run. Without it, the engine's default |

| Request | What it does |
| --- | --- |
| `POST /v1/chat/{schemaID}` | Sends a message and streams the answer |
| `GET /v1/chat/{schemaID}/{threadId}` | The latest messages, and the runs still open |
| `GET /v1/chat/{schemaID}/{threadId}/runs/{workflowId}` | Streams a run from its start, on any replica |
| `DELETE /v1/chat/{schemaID}/{threadId}` | Deletes the conversation. The executions stay until their own retention ends |

```bash
curl -N https://fuse.example.com/v1/chat/support \
  -H "Authorization: Bearer fuse_..." -H "Content-Type: application/json" \
  -d '{"threadId":"order-7","runId":"msg-1","messages":[{"id":"msg-1","role":"user","content":"Where is my order?"}]}'
```

```
data: {"type":"RUN_STARTED","threadId":"order-7","runId":"msg-1", ...}
data: {"type":"TEXT_MESSAGE_START","messageId":"...","role":"assistant", ...}
data: {"type":"TEXT_MESSAGE_CONTENT","messageId":"...","delta":"It left ", ...}
data: {"type":"TEXT_MESSAGE_CONTENT","messageId":"...","delta":"yesterday.", ...}
data: {"type":"TEXT_MESSAGE_END","messageId":"...", ...}
data: {"type":"RUN_FINISHED","threadId":"order-7","runId":"msg-1", ...}
```

- `threadId` is the conversation, up to 128 characters, and `runId` the message. Both are generated when
  they are missing. The same `runId` sent again does not run the workflow twice: it follows the same run.
- Only the last message is used, as text. The earlier ones in the request are ignored, because the engine
  has them. Images, tools of the client and `resume` are not supported.
- The trigger input is the same as over A2A: `message`, `contextId`, `messageId`, and `data` with what came
  in `forwardedProps`.
- The answer does not depend on the connection. When it is cut, read the conversation, find the run in
  `openRuns` and follow it. The id of the execution is also in the header `X-Fuse-Workflow-Id`.
- The answer appears piece by piece when the run is on the replica that has the connection, which is the
  case for a new message. On another replica each text appears once it is complete.
- A failed run ends with `RUN_ERROR` and `code` `failed`, or `canceled`. The reason is only in the trace.
- To stop a run, cancel its workflow.

With `API_AUTH_ENABLED=true` reading needs the scope `read` and sending `write`. The key works on the whole
REST API, and gives every conversation of every workflow. **Keep it on your server**: let your app check who
the user is and which `threadId` they may use, and call Fuse from there.

---

## Common responses

### Errors

```json
{
  "message": "Description of the error",
  "code": "ERROR_CODE",
  "fields": ["field1", "field2"]
}
```

### Error codes

| Code | HTTP | Description |
| ---- | ---- | ----------- |
| `BAD_REQUEST` | 400 | Invalid request |
| `UNAUTHORIZED` | 401 | Missing or invalid API key |
| `FORBIDDEN` | 403 | The API key lacks the scope the request needs |
| `ENTITY_NOT_FOUND` | 404 | Resource not found, for example a trigger that names an unknown schema |
| `INTERNAL_SERVER_ERROR` | 500 | Unexpected server error |

---

# Implemented endpoints

These routes are registered in [`internal/actors/mux_worker.go`](../internal/actors/mux_worker.go) and match the current server behavior.

## Health check

**`GET /health`**

```bash
curl http://localhost:9090/health
```

Response example:

```json
{
  "message": "OK"
}
```

---

## Trigger workflow

**`POST /v1/workflows/trigger`**

Starts a new workflow instance for the given schema.

**Body** ([`internal/dtos/workflow.go`](../internal/dtos/workflow.go)):

| Field | Type | Required | JSON key |
| ----- | ---- | -------- | -------- |
| Schema ID | string | yes | `schemaID` |
| Idempotency key | string | no | `idempotencyKey` |
| Environment | string | no | `environment` |
| Input | object | no | `input` |

`input` is passed to the trigger node. Edges that leave the trigger node read its fields with a
flow mapping, for example `{"source": "flow", "variable": "start.orderId", "mapTo": "orderId"}`
when the trigger node is `start`. Webhook, event, cron and message triggers fill the same input.

```json
{
  "schemaID": "my-workflow-schema"
}
```

**Response** (200): `schemaId`, `workflowId`, `code` (e.g. `"OK"`).

```bash
curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{"schemaID":"my-workflow-schema"}'
```

**`GET /v1/workflows/{workflowID}`** returns `workflowId`, `status` and, for an execution that failed,
the `failureNotices` sent about it ([failure notices](FAILURE-NOTICES.md)).

---

## Workflow schema

### Upsert schema

**`PUT /v1/schemas/{schemaID}`**

Path parameter: `schemaID` — same identifier you pass in `POST /v1/workflows/trigger` as `schemaID`.

**Body:** [`GraphSchema`](../internal/workflow/graph_schema.go): requires `id`, `name`, `nodes`, `edges`. Each node uses `id` and `function` (package path / function id). Edges require `id`, `from`, `to`, and may include `conditional`, `input`, `onError`. `onFailure` says who to tell when the workflow fails: see [failure notices](FAILURE-NOTICES.md).

Minimal example:

```json
{
  "id": "smallest-test",
  "name": "Smallest test",
  "nodes": [
    { "id": "n1", "function": "fuse/pkg/debug/nil" },
    { "id": "n2", "function": "fuse/pkg/debug/nil" }
  ],
  "edges": [
    { "id": "e1", "from": "n1", "to": "n2" }
  ]
}
```

Response (200): `{ "schemaId": "<schemaID>" }`.

#### Limit simultaneous runs

`concurrency` caps how many executions of a schema run at once (1 to 1000). The others wait.

```json
"concurrency": { "limit": 2, "key": "input.customerId" }
```

`key` is optional. It is an [expression](https://expr-lang.org/docs/language-definition) over the
trigger input, read once when the execution arrives, and each value gets its own limit. The example
runs up to two executions per customer. It can combine fields
(`input.region + ":" + input.customerId`) and use `string`, `lower`, `upper`, `trim` and `int`.

Executions whose key is missing, empty, or not a text, number or boolean share one limit. The same
happens, with a warning in the log, when the expression fails. Limits count per replica, not across
replicas ([ADR-0016](adr/0016-concurrency-and-rate-limiting.md)).

### Validate schema

**`POST /v1/schemas/{schemaID}/validate`**

Checks a schema and saves nothing. The body is the one of the upsert. The answer is 200 with every
problem at once, also when the body is not valid JSON:

```json
{
  "schemaId": "my-workflow",
  "valid": true,
  "problems": [
    {
      "severity": "warning",
      "code": "input_type_mismatch",
      "path": "edges[0].input[0].value",
      "edge": "start-to-sum",
      "message": "the node fails when it runs: parameter \"values\": expected []float64, got string"
    }
  ]
}
```

| Severity | Meaning |
| --- | --- |
| `error` | A save refuses the schema. `valid` is `false`. |
| `warning` | A save accepts it, but the workflow will not run as written. |

Warnings cover what a run gets wrong without failing: unknown fields and inputs, values of the wrong
type, outputs that do not exist or are not ready yet, conditions that are ignored or never match,
nodes that no path reaches, loops without an `each` edge, sub-workflows that are not saved, and
triggers that never start. The [codes](../internal/workflow/schema_report.go) do not change with the
text of the messages.

It does not check secrets, credentials or environments, the payload of the trigger, or the values
inside an input. Like the upsert, it needs a key with the `write` scope.

The same check from the command line, for one file or many:

```bash
fuse workflow validate examples/workflows/*.json
```

It runs offline with the built-in packages, and exits with an error when a file has one. `--strict`
fails on warnings too. `--server https://fuse.example.com` asks a running engine, which also knows
its other packages and saved workflows; the key comes from `FUSE_API_KEY`.

### Get schema

**`GET /v1/schemas/{schemaID}`**

Returns the stored graph schema JSON (same shape as upsert body).

---

## Data models

Named, versioned JSON Schemas that workflows validate data against and map SQL rows to. The calls
under `/v1/data-models` are in [Data models](DATA-MODELS.md).

---

## Packages

### List packages

**`GET /v1/packages`**

Returns `{ "metadata": { "total", "page", "size" }, "items": [ ... ] }`.

### Get package

**`GET /v1/packages/{packageID}`**

### Register or update package

**`PUT /v1/packages/{packageID}`**

Request/response shapes follow handler and Swagger definitions; see `/docs` for the full package document model.

### Import a package from OpenAPI

**`POST /v1/packages/openapi`**

Turns an OpenAPI 3.0 or 3.1 document into a package with one `rest` function per operation. A `rest` function calls the API directly from the engine, with no worker.

| Field | Description |
| --- | --- |
| `spec` | The document: a JSON object, or a string with JSON or YAML |
| `specUrl` | Used when `spec` is empty: the engine downloads the document (at most 20 MB, redirects only on the same host, up to 5). Relative `servers` URLs resolve against it |
| `packageId` | Optional. Defaults to a slug of `info.title` |
| `baseUrl` | Optional. Overrides the document's `servers` |
| `operations` | Optional. Keep only these function ids |
| `dryRun` | Return the package without saving it |

```bash
curl -X POST http://localhost:9090/v1/packages/openapi \
  -H "Content-Type: application/json" \
  -d '{"specUrl": "https://api.example.com/openapi.yaml", "packageId": "acme/todo"}'
```

Response (201, or 200 with `dryRun`): `message`, `saved`, `package` (same shape as `GET /v1/packages/{packageID}`) and `skipped` (operations left out, with the reason).

How an operation becomes a function:

- The function id is the `operationId` (or `<method>-<path>` when there is none).
- Path, query, header and cookie parameters become inputs with the same name. When two names clash, the input gets the location as a prefix (`query_id`).
- A JSON or form body with properties becomes one input per top-level property; any other body is one `body` input.
- Each security scheme becomes a string input named after the scheme. Fill it with a credential reference, for example `"{{credential:todo-api.token}}"`. Bearer, basic (`user:password`), apiKey, and OAuth access tokens are supported.
- Every function also accepts `baseUrl`, `headers` (extra request headers) and `timeout` (seconds, default 30, at most 300).
- `ai/agent` offers these functions as tools only when its `allowedTools` lists them, so an imported API does not push an agent past a provider's tool limit. Credential references are not resolved in the tool arguments the model writes. To give such a tool a credential, bind the input on the agent node with `toolBindings` (ADR-0042); the model then never sees it.
- The output is `status`, `headers` and `body` (parsed JSON when the response is JSON). A non-2xx status fails the node with the same output. A body over 10 MB is cut, kept as text, and `truncated` is set.

- A call follows redirects only on the host of the first request, so a credential in a header does not reach another host.

Limits: at most 1,000 operations and 50,000 function inputs per document, and a body with more than 128 properties becomes one `body` input. The conversion has a fixed work budget and the generated package is capped at about 8 MB; past any of these the import returns `400`. Descriptions are cut at 1 KB and list at most 20 enum values, a default is kept only when it is a scalar up to 256 bytes, and a server URL or a `$ref` pointer longer than 2 KB or 1 KB is rejected or left unresolved.

Not supported yet: Swagger 2.0, multipart bodies and external `$ref`s.

### Package workers

A package can run in its own service, a worker ([ADR-0037](adr/0037-package-workers-over-http.md)).
Register it with an `endpoint` and give its functions `"transport": "http"`:

```json
{
  "id": "acme/greeter",
  "endpoint": "http://greeter-worker:9100",
  "functions": [
    {
      "id": "hello",
      "metadata": {
        "transport": "http",
        "input": { "parameters": [{ "name": "name", "type": "string", "required": true }] },
        "output": { "parameters": [{ "name": "greeting", "type": "string" }] }
      }
    }
  ]
}
```

For each node that uses `acme/greeter/hello`, the engine calls `POST {endpoint}/execute`:

```json
{
  "packageId": "acme/greeter",
  "functionId": "hello",
  "workflowId": "550e8400-e29b-41d4-a716-446655440000",
  "execId": "000001a2-7b37-8000-bc3d-2805620a1b2c",
  "environment": "default",
  "input": { "name": "Ana" }
}
```

The worker answers `200` with `{"status": "success", "data": {"greeting": "hello Ana"}}` (or
`"status": "error"`), or `202` and posts the same output later as `{"result": {...}}` to
`POST /v1/workflows/{workflowId}/execs/{execId}`. Any other status fails the node.

| Variable | Default | Meaning |
| --- | --- | --- |
| `PACKAGE_WORKERS_TOKEN` | empty | Sent to workers as `Authorization: Bearer <token>`. Requires `PACKAGE_WORKERS_ALLOWED_HOSTS`: the engine refuses to start with a token and no allowlist. |
| `PACKAGE_WORKERS_TIMEOUT` | `5m` | Longest wait for one worker call. |
| `PACKAGE_WORKERS_ALLOWED_HOSTS` | empty | Comma separated hosts (`host` or `host:port`) that endpoints may use. When set, registration and execution reject any other host. |

Secret inputs reach the worker in plaintext, so keep the endpoint on a private network or TLS.
Set `PACKAGE_WORKERS_ALLOWED_HOSTS` in any deployment where API callers are not fully trusted:
the input and the token go to whatever endpoint a package names. The engine does not follow
redirects from a worker. Package IDs under `fuse/` and `system` are reserved for the built-in
packages: registering one returns `400`, and a registration never replaces a built-in function.

---

## Webhooks

`POST /v1/hooks/{path}` triggers the schema whose `triggerConfig` is a webhook with that `path`.
The JSON body becomes the trigger input (a non JSON body arrives as `{"body": "<text>"}`).
Routes are looked up on every request, so a schema saved on any replica is routed at once.

```json
"triggerConfig": {
  "type": "webhook",
  "webhook": {
    "path": "/hooks/stripe",
    "secret": "{{credential:stripe.webhookSecret}}",
    "environment": "production",
    "verify": { "type": "stripe", "toleranceSeconds": 300 },
    "response": { "status": 200, "body": "ok" }
  }
}
```

- `secret`: a literal, or a `{{secret:NAME}}` / `{{credential:ID.FIELD}}` reference resolved in
  `environment` (default: the engine's `FUSE_ENVIRONMENT`). When set, every request is verified.
- `verify.type`:
  - `hmac` (default): HMAC of the raw body. `header` (default `X-Hub-Signature-256`), `prefix`
    (default `sha256=` with the default header, none with a custom one), `algorithm` (`sha256`,
    `sha1`, `sha512`) and `encoding` (`hex`, `base64`). Covers GitHub, Meta and Shopify.
  - `stripe`: `t=<unix>,v1=<hex>` over `<t>.<body>`, rejected when older than
    `toleranceSeconds` (default 300).
  - `token`: the `header` (default `X-Telegram-Bot-Api-Secret-Token`) must equal the secret.
- `challenge.verifyToken`: answers Meta's `GET /v1/hooks/{path}?hub.mode=subscribe&hub.verify_token=...&hub.challenge=...`
  with the challenge as text when the token matches, `403` otherwise. It can hold a reference.
- `response`: replaces the default JSON reply (`status`, `body`, `contentType`).
- `telegram`: points a Telegram bot at this route when the schema is saved or a version is
  activated, and deletes the bot's webhook when the trigger goes away. `token` is the bot token
  (a credential reference), `allowedUpdates` and `dropPendingUpdates` are passed to `setWebhook`.
  The trigger's `secret` is sent as Telegram's `secret_token`, so use `verify.type` `token`. The
  engine builds the URL from `PUBLIC_URL`. The save response says what happened in
  `telegramWebhook` (`action` is `set`, `deleted` or `failed`, with `error`); the schema is saved
  either way. See [the Telegram package](packages/telegram.md).

A failed signature returns `400`; a secret reference that cannot be resolved returns `500`.

Cron triggers are re-read every 30 seconds on every replica, so cron schedules added, changed or
removed after startup apply without a restart. `cron.timezone` is honored.

## Async function result

**`POST /v1/workflows/{workflowID}/execs/{execID}`**

Submits completion for an async node execution. Body wraps [`FunctionOutput`](../pkg/workflow/fn_output.go): `status` (e.g. `"success"`) and `data` (object).

```json
{
  "result": {
    "status": "success",
    "data": {}
  }
}
```

Response (200): `workflowID`, `execID`, `code`.

```bash
curl -X POST "http://localhost:9090/v1/workflows/$WF_ID/execs/$EXEC_ID" \
  -H "Content-Type: application/json" \
  -d '{"result":{"status":"success","data":{}}}'
```

A step that waits for a person ([approvals](#approvals)) refuses this call with 409
`APPROVAL_REQUIRED`: only the link sent to the person answers it.

---

## Approvals

**`GET /v1/workflows/{workflowID}/approvals`**

Lists what a workflow asked people with [`fuse/pkg/approval/request`](packages/approval.md), oldest
first. The links are never returned.

```json
{
  "approvals": [
    {
      "id": "0b0e5c0a-6f0f-4f0e-9d3f-5a7a3f1f2c11",
      "execId": "000001a2-a4e4-8001-afe7-df4c0537c475",
      "title": "Pay invoice 1234",
      "status": "approved",
      "createdAt": "2026-12-23T12:00:00Z",
      "expiresAt": "2026-12-25T12:00:00Z",
      "decidedAt": "2026-12-23T12:30:00Z",
      "decidedBy": "approver@example.com",
      "comment": "ok",
      "recipients": [
        { "channel": "email", "address": "approver@example.com", "notifiedAt": "2026-12-23T12:00:01Z" }
      ]
    }
  ]
}
```

`status` is `pending`, `approved`, `rejected` or `expired`.

**`GET` and `POST /approvals/{token}`** is the page a person answers on. It is outside `/v1` and needs
no API key: the token in the address is the credential. Opening it changes nothing; only the form does.

---

## Awakeables (`system/wait`)

A `system/wait` node puts the workflow to sleep until someone resolves its awakeable, or until its
timeout passes.

**`GET /v1/workflows/{workflowID}/awakeables`** lists what the workflow is waiting on now, oldest
first. The list is empty when it waits on nothing. An unknown workflow answers `404`.

```json
{
  "items": [
    {
      "awakeableId": "0b0f3c1e-7f55-4f0a-9d8c-2f9a7c1d6e11",
      "workflowId": "550e8400-e29b-41d4-a716-446655440000",
      "nodeId": "wait-approval",
      "execId": "0-0193c1d2",
      "createdAt": "2026-12-23T12:00:00Z",
      "deadlineAt": "2026-12-24T12:00:00Z"
    }
  ]
}
```

`deadlineAt` is left out when the wait has no timeout. The awakeable keeps its ID and its deadline
when the engine restarts.

**`POST /v1/awakeables/{awakeableID}/resolve`** continues the workflow. The node outputs `data`.
An awakeable that was already resolved, timed out or cancelled answers `400`.

```bash
curl -X POST "http://localhost:9090/v1/awakeables/$AWAKEABLE_ID/resolve" \
  -H "Content-Type: application/json" \
  -d '{"data":{"approved":true}}'
```

---

## Schema structure (reference)

- **Graph:** `id`, `name`, `nodes[]`, `edges[]`, optional `metadata`, `tags`, `timeout`, `onFailure` ([failure notices](FAILURE-NOTICES.md)).
- **Node:** `id`, `function`, optional `retry`, `timeout`, `merge`.
- **Edge:** `id`, `from`, `to`, optional `conditional` (`name`, `value`), `input[]` ([`InputMapping`](../internal/workflow/edge_schema.go): `source`, `mapTo`, optional `variable` / `value`), `onError`.
  A value that does not fit the type of the input fails the node, and an `onError` edge can catch it. A missing value is not an error ([ADR-0064](adr/0064-inputs-of-the-wrong-type-fail-the-node.md)).

Real examples: [`examples/workflows/`](../examples/workflows/).

---

## Execution flow (today)

1. `PUT /v1/schemas/{schemaID}` — define or update the workflow.
2. `POST /v1/workflows/trigger` — start an instance (`schemaID` in body).
3. For async steps, complete via `POST /v1/workflows/{workflowID}/execs/{execID}`.

---

## API versioning

All endpoints use the `/v1/` prefix. Breaking changes will introduce a new version prefix.

## Support

Issues and contributions: GitHub repository for this project.

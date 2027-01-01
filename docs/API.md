# FUSE Workflow Engine API

REST API for managing workflow schemas, packages, and executions. All endpoints use JSON unless noted.

**Base URL (local):** `http://localhost:9090` — replace host/port in production.

**JavaScript SDK:** [fuse-sdk-js](https://github.com/open-source-cloud/fuse-sdk-js) runs steps and starts workflows from Node.js, Bun and NestJS.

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
| `worker` | Only taking and answering the steps of the packages in the `packages` of the key ([Workers](WORKERS.md)) |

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

To connect Claude Code, Codex, Gemini or Cursor, use [`fuse mcp install`](CLI.md#fuse-mcp).

Connecting needs a key with the `read` scope. Each tool runs the matching REST call with the
same key, so a tool that changes something (`upsert_schema`, `disable_schema`, `enable_schema`,
`delete_schema`, `delete_package`, `trigger_workflow`,
`cancel_workflow`, `retry_workflow`, `replay_workflow`, `replay_workflows`, `cancel_replay_batch`,
`pause_schedule`, `resume_schedule`, `backfill_schedule`, `cancel_backfill`, `resolve_awakeable`,
`resolve_by_key`, `upsert_data_model`, `create_data_model_from_sql`, `upsert_data_table`, and the ones that save, run or
cancel tests) needs `write`, and errors come back with the same codes as the REST API.

When the engine runs without API keys, `/mcp` answers `403` to a request that arrives on loopback with
a public host name, which protects a local engine from web pages. So behind a reverse proxy on the
same machine, turn the keys on.

| Tool | REST call |
| --- | --- |
| `list_schemas` | `GET /v1/schemas` |
| `get_schema` | `GET /v1/schemas/{schemaID}` |
| `validate_schema` | `POST /v1/schemas/{schemaID}/validate` |
| `upsert_schema` | `PUT /v1/schemas/{schemaID}` |
| `disable_schema` | `POST /v1/schemas/{schemaID}/disable` |
| `enable_schema` | `POST /v1/schemas/{schemaID}/enable` |
| `delete_schema` | `DELETE /v1/schemas/{schemaID}` |
| `trigger_workflow` | `POST /v1/workflows/trigger` |
| `get_workflow_result` | `GET /v1/workflows/{workflowID}/result` |
| `get_workflow` | `GET /v1/workflows/{workflowID}` |
| `get_workflow_trace` | `GET /v1/workflows/{workflowID}/trace` |
| `list_workflows` | `GET /v1/workflows` |
| `get_ai_spend` | `GET /v1/ai/spend` |
| `cancel_workflow` | `POST /v1/workflows/{workflowID}/cancel` |
| `retry_workflow` | `POST /v1/workflows/{workflowID}/retry` |
| `replay_workflow` | `POST /v1/workflows/{workflowID}/replay` |
| `replay_workflows` | `POST /v1/replays` |
| `get_replay_batch` | `GET /v1/replays/{batchID}` |
| `cancel_replay_batch` | `POST /v1/replays/{batchID}/cancel` |
| `list_schedules` | `GET /v1/schedules` |
| `list_schedule_runs` | `GET /v1/schemas/{schemaID}/schedule/runs` |
| `pause_schedule` | `POST /v1/schemas/{schemaID}/schedule/pause` |
| `resume_schedule` | `POST /v1/schemas/{schemaID}/schedule/resume` |
| `backfill_schedule` | `POST /v1/schemas/{schemaID}/schedule/backfills` |
| `list_backfills` | `GET /v1/schemas/{schemaID}/schedule/backfills` |
| `cancel_backfill` | `POST /v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel` |
| `list_packages` | `GET /v1/packages` |
| `get_package` | `GET /v1/packages/{packageID}` |
| `delete_package` | `DELETE /v1/packages/{packageID}` |
| `list_data_models` | `GET /v1/data-models` |
| `get_data_model` | `GET /v1/data-models/{model}` |
| `upsert_data_model` | `PUT /v1/data-models/{model}` |
| `create_data_model_from_sql` | `POST /v1/data-models/{model}/from-sql` |
| `list_data_tables` | `GET /v1/data-tables` |
| `upsert_data_table` | `PUT /v1/data-tables/{table}` |
| `query_data_table` | `POST /v1/data-tables/{table}/query` |
| `list_awakeables` | `GET /v1/workflows/{workflowID}/awakeables` |
| `resolve_awakeable` | `POST /v1/awakeables/{awakeableID}/resolve` |
| `resolve_by_key` | `POST /v1/awakeables/resolve` |
| `list_test_sets` | `GET /v1/test-sets` |
| `get_test_set` | `GET /v1/test-sets/{testSetID}` |
| `save_test_set` | `PUT /v1/test-sets/{testSetID}` |
| `save_test_examples` | `PUT /v1/test-sets/{testSetID}/examples` |
| `run_test_set` | `POST /v1/test-sets/{testSetID}/runs` |
| `list_test_runs` | `GET /v1/test-sets/{testSetID}/runs` |
| `get_test_run` | `GET /v1/test-runs/{runID}` |
| `list_test_results` | `GET /v1/test-runs/{runID}/results` |
| `cancel_test_run` | `POST /v1/test-runs/{runID}/cancel` |
| `compare_test_runs` | `GET /v1/test-runs/{runID}/compare/{otherID}` |

`list_workflows` returns 20 runs per page, or up to 50, without their inputs and results, so
that a page stays small in the context of an agent. `cancel_workflow`, `cancel_replay_batch` and
`cancel_backfill` are marked as destructive, and clients that follow the MCP hints ask the person
before they call them.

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
| `INVALID_INPUT` | 400 | The request does not fit the types a workflow declares. `problems` has a message for each field |
| `UNAUTHORIZED` | 401 | Missing or invalid API key |
| `FORBIDDEN` | 403 | The API key lacks the scope the request needs |
| `ENTITY_NOT_FOUND` | 404 | Resource not found, for example a trigger that names an unknown schema |
| `METHOD_NOT_ALLOWED` | 405 | The webhook has another method |
| `PAYLOAD_TOO_LARGE` | 413 | The body is over the limit of the webhook |
| `UNSUPPORTED_MEDIA_TYPE` | 415 | The webhook only takes JSON |
| `WORKFLOW_FAILED` | 500 | The workflow behind a webhook failed |
| `LEASE_LOST` | 409 | Another worker has the step, or its workflow ended |
| `WORKFLOW_ENDED` | 409 | A cancel of a workflow that already finished or failed |
| `WORKFLOW_DISABLED` | 409 | A new execution of a workflow that is [turned off](#turn-a-workflow-off-and-on) |
| `WORKFLOW_IN_USE` | 409 | A [delete](#delete-a-workflow) of a workflow that others start. `fields` has their ids |
| `PACKAGE_IN_USE` | 409 | A [delete](#delete-a-package) of a package that workflows need. `fields` has their ids |
| `WORKFLOW_UNDONE` | 409 | A retry of the failed step of a workflow that [undid](UNDO.md) its steps |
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
| Wait | duration | no | `wait` |

The answer comes after the execution and its input are saved, so an accepted execution runs even when
the node that accepted it stops. Its status is `untriggered` until it starts, for example while it
waits for a concurrency slot or for a [debounce](#join-repeated-events). A `500` means that nothing was accepted, and the same request can be
sent again. A body over 32 MiB gets a `413` with the code `PAYLOAD_TOO_LARGE`.

`input` is passed to the trigger node. Edges that leave the trigger node read its fields with a
flow mapping, for example `{"source": "flow", "variable": "start.orderId", "mapTo": "orderId"}`
when the trigger node is `start`. Webhook, event, cron and message triggers fill the same input.

A workflow without a `triggerConfig` starts only here, from the console or from another workflow. When no
other function fits as its first step, use `system/start`, which does nothing. An
[`input` contract](WORKFLOW-APIS.md) says what to send, and a console can show it as a form.

```json
{
  "schemaID": "my-workflow-schema"
}
```

**Response** (200): `schemaId`, `workflowId`, `code` (e.g. `"OK"`). With `wait`, for example `"10s"`, also
the `status` and the `output` or `error` of a workflow that ended in time, and otherwise a `202` with a
`resultUrl`. An input that does not fit the type the workflow declares gets a `400`. See
[Workflows as APIs](WORKFLOW-APIS.md).

```bash
curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{"schemaID":"my-workflow-schema"}'
```

**`GET /v1/workflows/{workflowID}/result`** returns the `output` or `error` of an execution that ended, or
`202` while it goes on. `?wait=10s` waits for it.

**`GET /v1/workflows/{workflowID}`** returns `workflowId`, `status`, the `metadata` of the run and, for
an execution that failed, the `failureNotices` sent about it ([failure notices](FAILURE-NOTICES.md)).
`endNotices` lists those sent to other systems when it ended ([run end notices](RUN-END-NOTICES.md)).
`aiSpend` is what its model calls cost. **`GET /v1/ai/spend`** adds up the cost of a period by workflow, day or
run metadata ([what was spent](AI-DATA.md#see-what-was-spent)). An
execution whose event was joined into a later one has `joinedInto`.

---

## Workflow runs

### List runs

**`GET /v1/workflows`**

Lists the runs of every schema, newest first. All parameters are optional:

| Parameter | Meaning |
| --- | --- |
| `schemaId` | Only runs of this schema |
| `status` | `untriggered`, `running`, `sleeping`, `finished`, `error` or `cancelled` |
| `from`, `to` | Only runs created in this period (RFC 3339) |
| `environment` | Only runs of this environment |
| `error` | Only failed runs whose error has this text, in upper or lower case |
| `parentId` | Only runs that this run started, as sub-workflows or by [asking another agent](AI-AGENTS.md#agents-that-ask-other-agents) |
| `meta.NAME` | Only runs with this value of `runMetadata`, see below. With more than one, all must match |
| `page`, `size` | Page from 1, and runs per page (20, at most 100) |

```bash
curl "http://localhost:9090/v1/workflows?status=error&from=2026-01-31T00:00:00Z"
```

```json
{
  "items": [
    {
      "workflowId": "550e8400-e29b-41d4-a716-446655440000",
      "schemaId": "my-workflow",
      "state": "error",
      "environment": "default",
      "error": "card refused",
      "metadata": { "client": "acme", "product": "billing" },
      "createdAt": "2026-01-31T10:00:00Z",
      "updatedAt": "2026-01-31T10:00:04Z"
    }
  ],
  "total": 1,
  "page": 1,
  "size": 20,
  "lastPage": 1
}
```

`GET /v1/schemas/{schemaID}/executions` gives the same list for one schema.

### Cancel a run

**`POST /v1/workflows/{workflowID}/cancel`**

Stops a running or sleeping run and its sub-workflows. The body can carry a `reason`. The engine stops
the run after it answers, so read the state with `GET /v1/workflows/{workflowID}`.

Finished steps that have an `undo` are [undone](UNDO.md) first, and the run is `running` until then. With
`"skipUndo": true` they stay as they are. That also stops a run that is undoing its steps.

An unknown run answers 404, and one that already finished or failed answers 409 `WORKFLOW_ENDED`.

A run whose history was deleted from the object store cannot go on after a restart, and stays open in case
the history comes back. A cancel ends it, without undoing its steps. The steps in its trace have no inputs
or outputs.

### Run metadata

`runMetadata` in the workflow schema says which values to keep for each run, so that runs can be found by
them:

```json
{
  "id": "send-invoice",
  "runMetadata": {
    "product": "billing",
    "client": "{{ input.client.id }}"
  }
}
```

`GET /v1/workflows?meta.client=acme&state=error` then returns the failed runs of that client.

- A value is text with `{{ }}` expressions over the trigger input. `string`, `int`, `lower`, `upper` and
  `trim` can be used in them.
- A workflow has up to 10 names, of letters, digits, `_` and `-`, that start with a letter.
- A value over 255 characters is cut. One that is empty or cannot be computed is left out and logged, and
  the run goes on.
- Only new runs get the values. A sub-workflow uses the `runMetadata` of its own schema.
- The values are stored as plain text and shown to whoever can list runs. Do not keep a secret or
  personal data in them. They are deleted with the run, except in the daily totals of
  [what AI nodes spent](AI-DATA.md#see-what-was-spent).

See [ADR-0098](adr/0098-run-metadata.md).

### Retry a run

**`POST /v1/workflows/{workflowID}/retry`**

| `strategy` | What it does |
| --- | --- |
| `from-failed` (default) | Continues a run in the `error` state from the last step that failed, under the same id. `execId` picks another failed step |
| `from-scratch` | Starts a new run with the same input and environment, and answers its id as `newWorkflowId` |

The answer is 202. With `from-failed` the step runs again with the input it had, and the state can still
read `error` for about a second after the answer, until the step starts. A run that [undid](UNDO.md) any of
its steps answers 409 `WORKFLOW_UNDONE` to `from-failed`: [replay](REPLAY.md) it instead.

---

**`GET /v1/workflows/{workflowID}/trace`** has each step with its input, its output and how long it took. While
the run has not ended, it has the steps so far.

**`GET /v1/workflows/{workflowID}/snapshot`** has the threads, the runs of each node and a timeline. By default it
also has every input and output, which the server reads into memory, so it makes one of these at a time. With
`?data=false` they are left out, `dataOmitted` is `true`, and `error` has at most 300 characters. Use it to follow a
run, or for a run with a lot of data.

## Workflow schema

### Upsert schema

**`PUT /v1/schemas/{schemaID}`**

Path parameter: `schemaID` — same identifier you pass in `POST /v1/workflows/trigger` as `schemaID`.

**Body:** [`GraphSchema`](../internal/workflow/graph_schema.go): requires `id`, `name`, `nodes`, `edges`. Each node uses `id` and `function` (package path / function id). Edges require `id`, `from`, `to`, and may include `conditional`, `input`, `onError`. `onFailure` says who to tell when the workflow fails: see [failure notices](FAILURE-NOTICES.md). `onEnd` says which systems to tell when it ends: see [run end notices](RUN-END-NOTICES.md).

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

`?comment=` keeps a comment with the new version, up to 1024 characters, for example the commit it comes from.

To publish a folder of files, see [Keep workflows in Git](WORKFLOWS-IN-GIT.md).

#### Limit simultaneous runs

`concurrency` caps how many executions of a schema run at once (1 to 1000), counted across all
replicas. The others wait their turn, oldest first for each key unless they have a `priority`.

```json
"concurrency": { "limit": 2, "key": "input.customerId" }
```

`key` is optional. It is an [expression](https://expr-lang.org/docs/language-definition) over the
trigger input, read once when the execution arrives, and each value gets its own limit. The example
runs up to two executions per customer. It can combine fields
(`input.region + ":" + input.customerId`) and use `string`, `lower`, `upper`, `trim` and `int`.

Executions whose key is missing, empty, or not a text, number or boolean share one limit. The same
happens, with a warning in the log, when the expression fails.

- An execution that waits has the status `untriggered` and can be cancelled. Its `timeout` starts to
  count when it starts to run.
- An execution holds its slot until it finishes, fails or is cancelled, also while it sleeps or
  waits for an approval or a sub-workflow.
- With a database, the queue survives a restart. When a replica dies, its executions keep their slots
  and go on elsewhere, or after a restart when there is one replica.
- Saving the schema with another `limit` changes it for those that wait. Without `concurrency`, all of
  them start.
- A manual retry of a failed node, and an execution that was running before the limit was added,
  count but do not wait, so the limit can be passed for a while.
- A sub-workflow counts against the limit of its own schema. Do not let a schema with a limit
  start itself as a sub-workflow and wait for it: the parent can hold the last slot.
- At most 100 workflows can wait one for the other. The next one is refused, and its step fails. A
  sub-workflow with `async` does not count, so a workflow can start its own next round that way.

`priority` is optional too. It is an expression that gives a number from -1000 to 1000, and decides
which of those that wait for the same limit starts first:

```json
"concurrency": { "limit": 2, "priority": "input.plan == \"paid\" ? 10 : 0" }
```

Each point is worth one minute of waiting. An execution of priority 10 passes those of priority 0 that
arrived up to 10 minutes before it, so the others still get their turn. A higher priority never stops
an execution that already runs. When the expression fails or does not give a number, the priority is 0,
with a warning in the log.

How it works: [ADR-0084](adr/0084-concurrency-limits-across-replicas.md) and
[ADR-0094](adr/0094-queue-priority-and-debounce.md).

#### Join repeated events

`debounce` joins events that repeat into one execution, which runs once they stop arriving:

```json
"debounce": { "key": "input.orderId", "wait": "30s", "maxWait": "5m" }
```

| Field | Meaning |
| --- | --- |
| `wait` | How long nothing may arrive before the execution starts, from `1s` to `24h` |
| `key` | Expression over the trigger input that says which events are the same, as in `concurrency`. Without it, all events of the workflow are |
| `maxWait` | The longest the first event waits while others keep arriving, at most `168h`. Default: ten times `wait` |

- The execution of the latest event runs, with the input of that event. The others get the status
  `cancelled`, and `joinedInto` in `GET /v1/workflows/{workflowID}` tells which one runs in their
  place. When yet another event follows, `joinedInto` changes to the newest.
- While it waits, an execution has the status `untriggered`. Cancelling it drops the events that were
  joined into it as well.
- It works across replicas and survives a restart. It starts up to `CONCURRENCY_POLL_INTERVAL` late.
  When a replica dies just as it receives an event, that event may run on its own, after the others.
- With `concurrency`, the debounce comes first, and only the execution that is left asks for a slot.
- A sub-workflow, a replay and a manual retry of a failed node start at once.
- It is refused together with chat, A2A, a cron trigger or a webhook that replies with the result,
  because each of their executions has to run.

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
inside an input. It needs a key with the `read` scope.

The same check from the command line, for one file or many:

```bash
fuse workflow validate examples/workflows/*.json
```

It runs offline with the built-in packages, and exits with an error when a file has one. `--strict`
fails on warnings too. `--server https://fuse.example.com` asks a running engine, which also knows
its other packages and saved workflows; the key comes from `FUSE_API_KEY`. The other commands are in
[Command line](CLI.md).

### Get schema

**`GET /v1/schemas/{schemaID}`**

Returns the stored graph schema JSON (same shape as upsert body).

### Turn a workflow off and on

```bash
curl -X POST http://localhost:9090/v1/schemas/daily-report/disable \
  -d '{"reason": "The source changed its layout"}'

curl -X POST http://localhost:9090/v1/schemas/daily-report/enable
```

A workflow that is off starts nothing new, on any replica, whatever would start it. `reason` is optional,
with up to 500 characters. `GET /v1/schemas` shows `enabled`, `disabledAt` and `disableReason`, and the
answer lists in `usedBy` the other workflows that start this one.

| What would start it | While it is off |
| --- | --- |
| `POST /v1/workflows/trigger`, a chat message, a call over A2A, a retry from scratch | Answers `409` with `WORKFLOW_DISABLED`. A2A answers "unsupported operation" |
| Schedule | Starts nothing. The times that pass are not run later. A new backfill answers `409`, and one in progress stops until the workflow is on |
| Webhook | Answers `404`, as an unknown path. Another workflow can use the path |
| Telegram | The webhook is removed from the bot, and set again when the workflow is turned on |
| Queue | The messages stay in the queue |
| E-mail | The recipient is refused, unless another workflow takes the address |
| Event | It is ignored |
| Another workflow, or an agent that asks it | The step fails, and says that the workflow is turned off |

What exists already goes on:

- Executions that run, sleep, or wait for an approval, an event or a concurrency slot end as usual. To
  stop them, [cancel](#cancel-a-run) them.
- A past execution can be replayed, or retried from the step that failed.
- The schema can be read and saved. A new version stays off until you turn the workflow on.

After it is turned on, the replica that got the request starts its schedule and queue at once, and the
others within 30 seconds. A schedule that was paused before stays paused.

### Delete a workflow

**`DELETE /v1/schemas/{schemaID}`**

It starts nothing new, as when it is off, and is not in the list any more: a request that names it answers
`404`. Executions that exist go on, and past ones keep their history and can be replayed, so its versions
stay in the database. The runs and the pause of its schedule are removed.

When another workflow starts it as a sub-workflow or as an agent to ask, the answer is `409` with
`WORKFLOW_IN_USE`. `?force=true` deletes it anyway, and those steps fail from then on. A workflow whose
id is only known when the step runs is not seen, and neither is one that calls it over HTTP: for example
an `onFailure` that posts to its webhook.

Saving a schema with the same id brings it back, turned on, as its next version.

---

## Data models

Named, versioned JSON Schemas that workflows validate data against and map SQL rows to. The calls
under `/v1/data-models` are in [Data models](DATA-MODELS.md).

---

## Data tables

Rows that workflows keep in your database, read with a filter over `POST` or the HTTP `QUERY` method. The
calls under `/v1/data-tables` are in [Data tables](DATA-TABLES.md#query-rows), and so is
[`/v1/graphql`](DATA-TABLES.md#graphql), which reads them with GraphQL.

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

`validations` of a parameter describe its values for people and tools. `["in=asc,desc"]` lists the only values it takes, and
the SDKs make types from it. The engine does not check them: the function does.

### Delete a package

**`DELETE /v1/packages/{packageID}`**

Removes a package that you registered or imported, and answers `{"packageId": "acme/erp"}`. The other
replicas forget it within `HA_CLAIM_SWEEP_INTERVAL`. A built-in package (`fuse/...` or `system`) answers `400`.

The answer is `409` with `PACKAGE_IN_USE`, and nothing changes, while:

- a saved workflow has a step of the package, the undo of a step, or an agent tool of it named in
  `allowedTools` or `toolBindings`;
- a workflow with executions that did not end has it in any of its versions, also when the workflow was
  deleted. Wait for them, or cancel them.

Change or [delete](#delete-a-workflow) those workflows first. After that, past executions that
used the package can still be read. A rollback to a version that uses it, or activating one, answers `400`.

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
- A JSON, form or multipart body with properties becomes one input per top-level property; any other body is one `body` input.
- A file (`format: binary`, or an `application/octet-stream` body) is given as a [file key](packages/sheet.md#files), or as an object with `file`, `content` or `contentBase64`, and optionally `filename` and `contentType`. A list sends several files in the same field.
- Each security scheme becomes a string input named after the scheme. Fill it with a credential reference, for example `"{{credential:todo-api.token}}"`. Bearer, basic (`user:password`), apiKey, and OAuth access tokens are supported.
- An OAuth scheme with the `clientCredentials` flow gets a second input, `<scheme>Client`. Fill it with `"{{credential:ID.clientId}}:{{credential:ID.clientSecret}}"` and Fuse gets the access token, keeps it until it expires and gets a new one when the API refuses it. An access token in the first input wins.
- Every function also accepts `baseUrl`, `headers` (extra request headers) and `timeout` (seconds, default 30, at most 300).
- `ai/agent` offers these functions as tools only when its `allowedTools` lists them, so an imported API does not push an agent past a provider's tool limit. Credential references are not resolved in the tool arguments the model writes. To give such a tool a credential, bind the input on the agent node with `toolBindings` (ADR-0042); the model then never sees it.
- The output is `status`, `headers` and `body` (parsed JSON when the response is JSON). A non-2xx status fails the node with the same output. A body over 10 MB is cut, kept as text, and `truncated` is set.

- A call follows redirects only on the host of the first request, so a credential in a header does not reach another host.

Limits: at most 1,000 operations and 50,000 function inputs per document, and a body with more than 128 properties becomes one `body` input. The conversion has a fixed work budget and the generated package is capped at about 8 MB; past any of these the import returns `400`. Descriptions are cut at 1 KB and list at most 20 enum values, a default is kept only when it is a scalar up to 256 bytes, and a server URL or a `$ref` pointer longer than 2 KB or 1 KB is rejected or left unresolved.

Not supported yet: Swagger 2.0, multipart bodies other than `multipart/form-data`, OAuth flows that need a person to sign in, and external `$ref`s.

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
  "stepKey": "000001a2-7b37-8000-bc3d-2805620a1b2c",
  "environment": "default",
  "input": { "name": "Ana" }
}
```

`stepKey` is the same each time the step runs again, also when `execId` is not. Use it to not do the work twice.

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

### Workers that ask for their steps

A worker that the engine cannot reach, such as a program behind a firewall, asks for its steps instead
([ADR-0097](adr/0097-workers-that-take-their-steps.md)). Its functions have `"transport": "pull"` and the
package needs no `endpoint`. [Workers](WORKERS.md) has the whole protocol, the Go SDK and the settings.

| Request | Does |
| --- | --- |
| `POST /v1/worker/take` | Gives steps to the worker, or waits for one |
| `POST /v1/worker/tasks/{taskId}/heartbeat` | Keeps a step for longer |
| `POST /v1/worker/tasks/{taskId}/result` | Sends the result of a step |
| `POST /v1/worker/tasks/{taskId}/release` | Gives a step back |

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
  - `svix`: the signature of [Svix](https://docs.svix.com) and Standard Webhooks, which Resend and many others use
    (`svix-id`, `svix-timestamp`, `svix-signature`, or the same with `webhook-`). The secret starts with `whsec_`. A
    message older than `toleranceSeconds` (default 300) is rejected, and one that is sent again starts no second run.
  - `token`: the `header` (default `X-Telegram-Bot-Api-Secret-Token`) must equal the secret.
  - `google`: the ID token that Google sends in `Authorization` (Pub/Sub push, Cloud Scheduler, Cloud
    Tasks, Eventarc). Needs `audience` and `serviceAccount`, both required, and no `secret`.
- `format`: `pubsub` for a Pub/Sub push subscription. See [push delivery](triggers/queue-pubsub.md#push-delivery).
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

`auth`, `request` and `reply` turn a webhook into an API that takes checked JSON and answers with the
result of the workflow: see [Workflows as APIs](WORKFLOW-APIS.md).

A failed signature returns `400` (`401` with `auth`); a secret reference that cannot be resolved returns `500`.

---

## Schedules

A schema with a `cron` trigger runs on a schedule. Schedules that are added, changed or removed apply
within 30 seconds, without a restart. [Cron triggers](triggers/schedule.md) explains the fields, what
happens to missed runs and how to get the date a run stands for.

| Endpoint | What it does |
| --- | --- |
| `GET /v1/schedules` | Lists the schedules, whether they are paused and their next runs |
| `GET /v1/schemas/{schemaID}/schedule` | Returns the schedule of a schema |
| `POST /v1/schemas/{schemaID}/schedule/pause` | Starts no more runs. Optional body: `{"reason": "..."}` |
| `POST /v1/schemas/{schemaID}/schedule/resume` | Starts again. `{"runMissed": true}` also runs the times that passed |
| `GET /v1/schemas/{schemaID}/schedule/runs` | Lists the runs, latest first. `page` (default 1) and `size` (default 20, at most 100) |
| `POST /v1/schemas/{schemaID}/schedule/backfills` | Runs a past period: `{"from": "2026-12-01", "to": "2026-12-23"}`. Answers `202` with how many runs it takes |
| `GET /v1/schemas/{schemaID}/schedule/backfills` | Lists the past periods, latest first |
| `POST /v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel` | Starts no more runs of a period |

A schema without a cron trigger answers `404`. While its workflow is
[turned off](#turn-a-workflow-off-and-on), a schedule shows that as its `error` and has no next runs.

## After another workflow

A schema with an `event` trigger starts when the run of another workflow ends, whatever started that run.
[Start after another workflow](triggers/workflow-ends.md) has the fields and what the workflow gets.

```json
"triggerConfig": {
  "type": "event",
  "event": { "eventType": "workflow.failed", "workflows": ["import-orders"] }
}
```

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

## Replays

Run an ended execution again from any step, or many of them. [REPLAY.md](REPLAY.md) explains which steps
run and which effects are repeated.

| Endpoint | What it does |
| --- | --- |
| `POST /v1/workflows/{workflowID}/replay` | Replays one execution. `202` with the new `workflowId` |
| `POST /v1/replays` | Replays many executions of a schema. `202` with a `batchId` |
| `GET /v1/replays/{batchID}` | Progress of a batch, and its executions, 100 at a time |
| `POST /v1/replays/{batchID}/cancel` | Stops the batch from starting more |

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
timeout passes. [Wait for an answer](WAITING-FOR-ANSWERS.md) shows how to use it with people.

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

`deadlineAt` is left out when the wait has no timeout, and `key` and `filter` are there when the wait has them. `confirm` is there when an agent [asks before it acts](AI-AGENTS.md#ask-before-acting). The awakeable keeps its ID and its deadline
when the engine restarts.

**`POST /v1/awakeables/{awakeableID}/resolve`** continues the workflow. The node outputs `data`.
An awakeable that was already resolved, timed out or cancelled answers `400`, and so does `data` that the
`filter` of the wait refuses. The wait then goes on.

```bash
curl -X POST "http://localhost:9090/v1/awakeables/$AWAKEABLE_ID/resolve" \
  -H "Content-Type: application/json" \
  -d '{"data":{"approved":true}}'
```

**`POST /v1/awakeables/resolve`** continues the workflow that waits for a `key`, when you do not know the ID.

```bash
curl -X POST "http://localhost:9090/v1/awakeables/resolve" \
  -H "Content-Type: application/json" \
  -d '{"key":"order:123","data":{"approved":true},"idempotencyKey":"message-987"}'
```

```json
{
  "items": [
    {
      "workflowId": "550e8400-e29b-41d4-a716-446655440000",
      "awakeableId": "0b0f3c1e-7f55-4f0a-9d8c-2f9a7c1d6e11",
      "status": "resolved"
    }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `key` | Text or a number. Required |
| `data` | What the wait outputs, an object |
| `environment` | Where the workflows run. Empty is the default of the server |
| `all` | Resolve every wait for the key. Otherwise only the one that began last |
| `idempotencyKey` | The same request again answers the same waits, and no other |

When no workflow waits for the key, or no filter accepts the data, the answer is `404`.

---

## Test sets

Saved examples that score the AI steps of a workflow. [AI-TESTS.md](AI-TESTS.md) explains them with an
example.

| Request | What it does |
| --- | --- |
| `GET /v1/test-sets` | Lists the test sets |
| `PUT`, `GET`, `DELETE /v1/test-sets/{testSetID}` | Saves, reads or deletes one, with its examples and runs |
| `PUT /v1/test-sets/{testSetID}/examples` | Adds up to 500 examples, or replaces the ones with the same id. The body has up to 32 MiB |
| `GET /v1/test-sets/{testSetID}/examples` | Lists the examples (`offset`, `limit` up to 200) |
| `DELETE /v1/test-sets/{testSetID}/examples/{exampleID}` | Deletes an example. Past runs keep its result |
| `POST /v1/test-sets/{testSetID}/runs` | Starts a run and answers `202` |
| `GET /v1/test-sets/{testSetID}/runs` | Lists the runs, newest first |
| `GET /v1/test-runs/{runID}` | The state and the score so far |
| `GET /v1/test-runs/{runID}/results` | The answer of each example (`status`, `offset`, `limit` up to 200) |
| `POST /v1/test-runs/{runID}/cancel` | Stops a run |
| `GET /v1/test-runs/{runID}/compare/{otherID}` | Two runs on the examples both of them tried |

---

## Schema structure (reference)

- **Graph:** `id`, `name`, `nodes[]`, `edges[]`, optional `metadata`, `tags`, `timeout`, `spendLimit` ([spending limits](AI-DATA.md#spending-limits)), `onFailure` ([failure notices](FAILURE-NOTICES.md)), `onEnd` ([run end notices](RUN-END-NOTICES.md)), `runMetadata` ([run metadata](#run-metadata)), `input` and `output` ([types](WORKFLOW-APIS.md)).
- **Node:** `id`, `function`, optional `retry`, `timeout`, `merge`, `undo` ([undo steps](UNDO.md)).
- **Edge:** `id`, `from`, `to`, optional `conditional` (`name`, `value`), `input[]` ([`InputMapping`](../internal/workflow/edge_schema.go): `source`, `mapTo`, optional `variable` / `value`), `onError`.
  A value that does not fit the type of the input fails the node, and an `onError` edge can catch it. A missing value is not an error ([ADR-0064](adr/0064-inputs-of-the-wrong-type-fail-the-node.md)).
- **Branches:** every edge that matches is followed, and an edge without `conditional` always matches. Branches that run together meet at the next node they share, which starts once and waits only for the branches that ran.

Real examples: [`examples/workflows/`](../examples/workflows/).

---

## Execution flow (today)

1. `PUT /v1/schemas/{schemaID}` — define or update the workflow.
2. `POST /v1/workflows/trigger` — start an instance (`schemaID` in body).
3. For async steps, complete via `POST /v1/workflows/{workflowID}/execs/{execID}`.

---

## API versioning

All endpoints use the `/v1/` prefix. It is the version of the API, not of Fuse. Until Fuse 1.0 a field or an
answer can still change under `/v1/`, and the release notes say so. From 1.0 on, breaking changes will
introduce a new version prefix. See [Versions](VERSIONS.md).

## Support

Issues and contributions: GitHub repository for this project.

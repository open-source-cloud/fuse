# FUSE Workflow Engine API

REST API for managing workflow schemas, packages, and executions. All endpoints use JSON unless noted.

**Base URL (local):** `http://localhost:9090` — replace host/port in production.

**OpenAPI:** With the server running, use Swagger UI at `/docs` (see [README.md](../README.md) and [docs/README.md](README.md)).

---

## Authentication

Not required today; may change in a future version.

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
| `ENTITY_NOT_FOUND` | 404 | Resource not found |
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

---

## Workflow schema

### Upsert schema

**`PUT /v1/schemas/{schemaID}`**

Path parameter: `schemaID` — same identifier you pass in `POST /v1/workflows/trigger` as `schemaID`.

**Body:** [`GraphSchema`](../internal/workflow/graph_schema.go): requires `id`, `name`, `nodes`, `edges`. Each node uses `id` and `function` (package path / function id). Edges require `id`, `from`, `to`, and may include `conditional`, `input`, `onError`.

Minimal example:

```json
{
  "id": "smallest-test",
  "name": "Smallest test",
  "nodes": [
    { "id": "n1", "function": "fuse/pkg/debug/nil" }
  ],
  "edges": []
}
```

Response (200): `{ "schemaId": "<schemaID>" }`.

### Get schema

**`GET /v1/schemas/{schemaID}`**

Returns the stored graph schema JSON (same shape as upsert body).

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

---

## Schema structure (reference)

- **Graph:** `id`, `name`, `nodes[]`, `edges[]`, optional `metadata`, `tags`, `timeout`.
- **Node:** `id`, `function`, optional `retry`, `timeout`, `merge`.
- **Edge:** `id`, `from`, `to`, optional `conditional` (`name`, `value`), `input[]` ([`InputMapping`](../internal/workflow/edge_schema.go): `source`, `mapTo`, optional `variable` / `value`), `onError`.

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

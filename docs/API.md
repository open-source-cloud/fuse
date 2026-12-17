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

### Import a package from OpenAPI

**`POST /v1/packages/openapi`**

Turns an OpenAPI 3.0 or 3.1 document into a package with one `rest` function per operation. A `rest` function calls the API directly from the engine, with no worker.

| Field | Description |
| --- | --- |
| `spec` | The document: a JSON object, or a string with JSON or YAML |
| `specUrl` | Used when `spec` is empty: the engine downloads the document. Relative `servers` URLs resolve against it |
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
- Every function also accepts `baseUrl`, `headers` (extra request headers) and `timeout` (seconds, default 30).
- The output is `status`, `headers` and `body` (parsed JSON when the response is JSON). A non-2xx status fails the node with the same output.

Not supported yet: Swagger 2.0, multipart bodies and external `$ref`s.

---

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

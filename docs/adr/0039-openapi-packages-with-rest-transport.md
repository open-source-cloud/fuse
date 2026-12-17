# 0039. Packages generated from OpenAPI, run by a "rest" transport

- Status: Proposed
- Date: 2026-12-17
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Calling a third-party API from a workflow today means one `fuse/pkg/http/request` node per call,
with the host, path, method, headers and body typed by hand. Most APIs already publish an OpenAPI
document that says all of this. We want to turn that document into a package whose functions are
the API's operations, with typed inputs, so a node (or an `ai/agent` tool call) can call
`acme/todo/createTodo` with `title` and a credential instead of building a request.

## Decision Drivers

- No code generation, build step or worker per API: importing a document should be one API call.
- Generated functions must keep working after a restart and on every replica, so they cannot rely
  on a Go function pointer (`PackagedFunction.Function` is not persisted).
- Credentials must stay out of schemas and logs (ADR-0031).
- Must not change the worker transport (`http`, ADR-0037), which calls a FUSE worker, not an API.

## Considered Options

- A new `rest` transport whose request is described by data in the function metadata
- Generate a worker (ADR-0037) per API that proxies to it
- Expand each operation into a preset `fuse/pkg/http/request` node at schema upsert time

## Decision Outcome

Chosen option: **a `rest` transport described by data**, because it needs nothing but the package
document to run, survives persistence like any other package data, and keeps typed inputs per
operation.

- `FunctionMetadata.http` (`workflow.HTTPOperation`) records the base URL, method, path template,
  and which input fills each path, query, header and cookie parameter, the body (whole or per
  top-level property) and each credential (bearer, basic, apiKey).
- `MapToRegistryPackage` builds a `RESTFunctionTransport` from that data, so the function is
  executable after a reload from storage. The call is synchronous and returns
  `{status, headers, body}`; a non-2xx status is a function error with the same data.
- `POST /v1/packages/openapi` converts an OpenAPI 3.0 or 3.1 document (JSON or YAML, inline or by
  URL) and saves it through the package service. `dryRun` returns the package without saving.
- Each security scheme becomes a string input meant to be filled with `{{credential:ID.FIELD}}`,
  which the engine resolves and redacts as for any other node.

### Consequences

- Good: any API with an OpenAPI document becomes nodes and agent tools in one call.
- Good: the package is plain data, so it replicates and reloads like other packages.
- Bad: the engine makes outbound calls on behalf of schema authors (already true of
  `fuse/pkg/http/request`). Deployments that need egress control must enforce it at the network.
- Neutral: Swagger 2.0, multipart bodies, external `$ref`s and OAuth token flows are out of scope
  for now; such operations are reported as skipped.
- Neutral: PostgreSQL gains the `rest` value in `transport_type` (migration 000014). Other drivers
  that mirror that enum need the same value.

## Pros and Cons of the Options

### Generate a worker per API

- Good: reuses ADR-0037 unchanged.
- Bad: one service to build, deploy and keep alive per API, for what is a plain HTTP call.

### Expand into `fuse/pkg/http/request` nodes

- Good: no new transport.
- Bad: inputs are untyped strings again, the operation is lost after expansion, and agents cannot
  see the API's operations as tools.

## More Information

- Converter: `internal/packages/openapi`. Transport: `internal/packages/transport/rest.go`.
- Related: ADR-0031 (credentials), ADR-0037 (worker packages over HTTP).

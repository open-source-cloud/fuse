# 0037. Package workers over HTTP

- Status: Accepted
- Date: 2026-12-15
- Deciders: FUSE maintainers

## Context and Problem Statement

Some functions should not live in the engine binary: a browser needs Chromium and about 20
system libraries (ADR-0025), other modules need their own runtimes or scaling. The package
registry already accepts packages whose functions declare `transport: "http"`, but the engine
had no way to run them: they were registered as metadata only. Issue #107 asks for the browser
package to run as a separate worker so the engine stays small.

## Decision Drivers

- Keep heavy dependencies out of the engine image.
- Reuse what exists: package registration (`PUT /v1/packages`), async completion
  (`POST /v1/workflows/{id}/execs/{execID}`), and the always-async function model.
- Work with several engine replicas and several worker replicas behind a load balancer.
- Let a worker be written in any language.

## Considered Options

- **A. HTTP call per function execution** (chosen).
- **B. Workers pull jobs from a queue in Postgres.** Better for very long jobs, but every worker
  needs database access and its own polling.
- **C. gRPC.** Typed, but harder to write a worker in any language and to run behind PaaS routers.

## Decision Outcome

Chosen: **A.** A package carries an `endpoint`. For each function with `transport: "http"`, the
engine calls `POST {endpoint}/execute` with `{packageId, functionId, workflowId, execId,
environment, input}` off the function pool. The worker answers:

- `200` with a function output (`{"status": "success" | "error", "data": {...}}`) when it is done;
- `202` when it will post the output later to `POST /v1/workflows/{workflowId}/execs/{execId}`
  (with an API key that has the write scope);
- anything else, which fails the node with the worker's answer.

A worker has no access to the object store, so a `200` answer can carry files next to the output:
`"files": [{"file": "<key>", "contentBase64": "..."}]`. The engine saves them under the `files/`
folder before the node finishes, and the node fails when one cannot be saved. The request has
`"acceptsFiles": true` when the engine does this. It is not set by older engines, nor when an agent
calls the function as a tool, because a model must not choose which file is replaced. A worker
should then refuse to make a file. Answers sent later, after a `202`, carry no files.

`PACKAGE_WORKERS_TOKEN` is sent as a bearer token so workers can reject other callers; the engine refuses to start with a token and no `PACKAGE_WORKERS_ALLOWED_HOSTS`, so the token only goes to listed hosts, and
`PACKAGE_WORKERS_TIMEOUT` (default 5m) bounds one call. Secret inputs are sent in plaintext, as an
internal function would read them, so the endpoint must be private or TLS. Worker functions can
also be agent tools: the agent waits for a `200`. The endpoint is part of the package data, so a
replica that loads the package from Postgres can call the worker too.

Whoever can register a package chooses where inputs and the token are sent, so registration is
guarded: package IDs under `fuse/` and `system` are reserved for the built-in packages (the API
answers `400`), the registry never replaces a code-backed function with a registered one, and
`PACKAGE_WORKERS_ALLOWED_HOSTS` (comma separated `host` or `host:port`), when set, limits
endpoints to the listed hosts at registration and again at execution. Worker calls do not follow
redirects, and a failed worker answer is cut to 4 KB before it reaches the node output.

### Consequences

- Good: any module can run in its own container, in any language, scaled on its own.
- Good: no new engine concepts; result routing, retries and timeouts of nodes work as before.
- Bad: one HTTP hop per execution, and long synchronous calls hold a connection (use `202`).
- Neutral: ADR-0025 placed the browser engine in process; with this ADR the browser runs as a
  worker that implements this protocol, and the in-process seam stays possible.

## More Information

- [ADR-0097](0097-workers-that-take-their-steps.md) adds the other way around: a worker that the engine cannot
  reach asks for its steps. Both ways stay, and each function chooses one.

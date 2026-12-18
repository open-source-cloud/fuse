# 0038. Go SDK over the HTTP API, no gRPC for now

- Status: Accepted
- Date: 2026-12-17
- Deciders: FUSE maintainers

## Context and Problem Statement

Other Go applications (the first one is a private control plane that orchestrates FUSE) need
to manage schemas, trigger workflows and follow executions without hand-writing HTTP calls.
The engine only serves an HTTP/JSON API today (documented with Swagger), and API keys are
being added as `Authorization: Bearer` on that same API (ADR-0034, PR #121). We need to
decide what the SDK talks to and where its types come from.

## Decision Drivers

- One contract to maintain: every route already exists in HTTP and Swagger.
- Callers make few calls per execution; the heavy work runs inside the engine.
- Importing the SDK must not pull the engine (ergo, database drivers, validators) into
  other applications.
- The SDK must not drift silently from the engine's JSON.

## Considered Options

- HTTP client over the existing API, with its own types
- gRPC service and generated Go client
- Both, HTTP and gRPC, behind one SDK

## Decision Outcome

Chosen option: **"HTTP client over the existing API, with its own types"**, in `pkg/fuse`.
It covers every `/v1` route plus health, uses only the standard library, and returns
`*APIError` for non-2xx answers. Its types are copies of the engine DTOs; contract tests in
`pkg/fuse/contract_test.go` compare their JSON fields with the engine types and round-trip
every file under `examples/workflows/`, so a change on one side fails CI until the other
follows. The `fuse.API` interface lists every operation, so callers can fake the engine in
tests and a second transport could implement it later.

### Consequences

- Good: no second server, no `.proto` to keep in step with the HTTP handlers.
- Good: works through any HTTP proxy or path prefix the engine already supports.
- Bad: no server streaming; following an execution means polling (`WaitForWorkflow`).
- Neutral: revisit gRPC if a caller needs high-volume calls or live execution events.

## Pros and Cons of the Options

### HTTP client over the existing API

- Good: reuses the API, auth and docs that exist.
- Good: zero third-party dependencies for SDK users.
- Bad: types are hand-copied (mitigated by the contract tests).

### gRPC service and generated client

- Good: generated, strongly typed client; streaming for live events.
- Bad: a second server, port and auth path in the engine, and a `.proto` contract to keep
  equal to the HTTP one.
- Bad: harder behind HTTP-only platforms and proxies.

### Both

- Bad: doubles the surface to test and document before any caller needs gRPC.

# 0036. MCP server as a thin layer over the HTTP API

- Status: Accepted
- Date: 2026-12-15
- Deciders: FUSE maintainers

## Context and Problem Statement

AI agents should be able to operate FUSE directly: list and save schemas, trigger workflows,
follow runs and resolve awakeables (#105). MCP is the common protocol for that. The engine
already has a REST API with validation, API key scopes (ADR-0034), idempotency and stable error
codes. The MCP server must not grow a second, drifting copy of that logic.

## Decision Drivers

- One source of truth for validation, auth and error codes.
- Tool inputs derived from existing DTOs, not written twice.
- Works behind a load balancer with several replicas.

## Considered Options

- **A. Tools call the engine router in process, forwarding the caller's key** (chosen).
- **B. Tools call services and actors directly.** Duplicates the checks that live in the HTTP
  handlers and needs its own scope mapping.
- **C. A separate MCP process that calls the public API.** One more thing to deploy.

## Decision Outcome

Chosen: **A.** The official Go SDK (`github.com/modelcontextprotocol/go-sdk`) serves `/mcp` in
stateless streamable HTTP mode. Connecting needs a `read` key; each tool builds the REST request,
copies the `Authorization` header and serves it through the same router, so `write` tools still
need `write`. Non-2xx responses become tool errors with the API's body. Input schemas are inferred
from the DTO and schema types. `MCP_ENABLED` (default true) turns the endpoint off.

### Consequences

- Good: new REST behavior reaches MCP with no extra code; scopes are enforced once.
- Good: stateless mode needs no session affinity.
- Bad: each tool call pays an in-process HTTP round trip (small next to workflow work).
- Neutral: tool results are the REST JSON as text; structured output schemas can come later.

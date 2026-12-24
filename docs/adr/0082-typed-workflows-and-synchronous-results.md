# 0082. Typed workflows, webhooks as APIs and synchronous results

- Status: Proposed
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A workflow takes any input, and a caller only gets its id. To serve an API with a workflow, someone has
to check the request inside it and poll for the result. A webhook passes only the body on and gives a
fixed reply. How does a workflow say what it takes and gives back, and how does a caller wait for it?

## Decision Drivers

- One place for the types, whatever starts the workflow.
- A bad request is refused before anything runs, with everything that is wrong with it.
- Works with several replicas, and behind platforms that cut a request after some seconds.
- What is stored in the history must not hold the credentials of a caller.
- Webhooks and schemas that exist keep working.

## Considered Options

For the types:

- **A. `input` and `output` on the workflow**, as JSON Schemas or data models (chosen).
- **B. Types on the webhook.** The HTTP API, MCP and sub-workflows would have none.

For the wait:

- **C. Read the database, with a notice inside the replica to answer sooner** (chosen).
- **D. A message between replicas.** Faster across replicas, but it needs the node network, which not every
  platform has.
- **E. Keep the request in the actor that runs the workflow.** The simplest, but a request that reaches
  another replica cannot do it.

## Decision Outcome

Chosen: **A** and **C**.

**Types.** The data model registry ([ADR-0060](0060-data-models.md)) compiles both, so there is one
validator. A second reading of the schema names every problem in words. Strict is the default: a caller who
misspells an optional field should hear about it. It is added when the schema is compiled, with
`unevaluatedProperties`, so models that use `allOf` can be strict too. Wrong types are always refused, and
only query and header values are read from text, because HTTP has no other way to send them.

The HTTP API and webhooks check the input before they start anything. The workflow actor checks it
again, which covers cron, events, queues and sub-workflows. It also checks the result, before the execution counts as finished.

**Webhooks.** `auth`, `request` and `reply` make a webhook an API. The method, the JSON content type and a
small size limit are only enforced then. Headers must be named, and names that look like credentials are
refused, because the trigger input is stored with the execution.

**The wait.** HTTP workers are few, so none of them waits: the worker leaves the rest of the reply to the
goroutine of the request. That one reads the execution when the replica reports a change, and otherwise
from every 50 ms down to once a second. The wait of A2A ([ADR-0063](0063-agent2agent-protocol.md)) uses the same code. An
execution that is parked, which the journal tells on any replica, is answered at once with a `202`.

**The reply.** `system/respond` is a normal step whose output is the reply. It is stored like any output,
so any replica can send it, and there is no new table.

### Consequences

- Good: a workflow can be an HTTP API without code around it.
- Good: no migration, and nothing changes for a schema that does not use it.
- Bad: across replicas an answer can take up to a second longer.
- Bad: a refused request leaves no execution behind, so it only shows in the reply.
- Bad: a waiting caller costs database reads, about one a second.
- Neutral: files are not accepted. Send an address where the workflow can download the file.

## More Information

Code: `internal/contract`, `internal/runwait`, `internal/workflow/contract.go`,
`internal/workflow/webhook_api.go`, `internal/handlers/webhook_request.go`. Guide:
[Workflows as APIs](../WORKFLOW-APIS.md).

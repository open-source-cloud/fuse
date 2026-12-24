# 0035. Cross-replica signal delivery through a Postgres queue

- Status: Accepted
- Date: 2026-12-15
- Deciders: FUSE maintainers

## Context and Problem Statement

Async function results and awakeable resolutions arrive over HTTP and must reach the workflow
actor that owns the workflow. The handlers sent the message to the local actor only. When FUSE
runs as several replicas behind a load balancer without an ergo mesh between them (Laravel
Cloud, most PaaS), a request that lands on a replica that does not own the workflow is lost
and the workflow sleeps forever (#103).

## Decision Drivers

- Work on platforms with no replica-to-replica TCP.
- No new infrastructure: Postgres is already required for HA.
- A retried HTTP request must not resume a workflow twice.
- Keep the single-replica and memory-driver paths unchanged.

## Considered Options

- **A. Postgres signal table, polled by the owning replica** (chosen).
- **B. Postgres LISTEN/NOTIFY only.** Notifications are lost when no replica is listening, so a
  table is needed anyway.
- **C. Forward the HTTP request to the owner.** Needs replica addresses and direct connectivity,
  which the target platforms do not give.
- **D. External broker (NATS, Redis).** New infrastructure for one feature.

## Decision Outcome

Chosen: **A.** Signals are written to `workflow_signals` with a unique key
(`async:<workflow>:<exec>` or `awakeable:<id>`), so a retried request is accepted once. The
replica that took the request claims and delivers the signal when it owns the workflow. Otherwise
a `signal_dispatcher` actor on each replica polls for unclaimed signals of the workflows it owns,
claims them and delivers them; a failed send releases the claim. Signals of ended workflows are
dropped periodically. With the memory driver there is no table and delivery stays local.

Since v0.35.0 a cancel (`cancel:<workflow>:<uuid>`) and the result of a sub-workflow
(`subworkflow:<child>`) take the same path when the workflow does not run on the replica that has
them.

### Consequences

- Good: multi-replica deployments work without a mesh; delivery survives a replica restart.
- Good: duplicate requests are absorbed by the unique key.
- Bad: up to one poll interval (`SIGNALS_POLL_INTERVAL`, default 1s) of extra latency when the
  request lands on a non-owner replica, plus a small steady query load.
- Neutral: LISTEN/NOTIFY can be added later to cut the latency without changing the table.

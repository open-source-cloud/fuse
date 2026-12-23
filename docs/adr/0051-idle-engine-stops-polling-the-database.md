# 0051. An idle engine stops polling the database

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

An engine with nothing to do still queried the database about 165 times a minute: the claim sweep
and heartbeat, the signal poll, the resync of cron, queue and email triggers, and the readiness
probe. A database that scales to zero when nobody uses it never got the chance to, and was billed
for every hour of the month (#170).

## Decision Drivers

- No work is lost or delayed when it arrives through this engine.
- Failover between nodes ([ADR-0018](0018-high-availability-and-clustering.md)) keeps working.
- The same behavior on PostgreSQL and MySQL ([ADR-0040](0040-mysql-persistence-driver.md)).

## Considered Options

- Longer polling intervals by default.
- Rely on PostgreSQL `LISTEN/NOTIFY` only. It holds a connection open and MySQL has no equivalent.
- Stop polling while there is provably nothing to poll for.

## Decision Outcome

Chosen option: **stop polling while there is nothing to poll for**.

The engine turns idle when, for `IDLE_AFTER` (default `5m`), it ran no workflow and received no
request that could change something, it is the only node in `node_heartbeats`, and no workflow in
the database is `untriggered`, `running` or `sleeping`. While idle, the claim round and the trigger
resyncs run once every `IDLE_CHECK_INTERVAL` (default `1h`), and `/readyz` repeats its last good
answer. Any request other than `GET`, `HEAD` and `OPTIONS`, or a workflow started by a cron, queue
or email trigger, ends the idle state at once. Setting either variable to `0` turns this off.

Signals are polled only while this node runs a workflow, idle or not.

Two rules keep other nodes safe:

- A node that wakes up sends a heartbeat before it claims a workflow, so a node that started
  meanwhile does not take it for dead.
- A node that shuts down releases its workflows and deletes its heartbeat, so the one left can turn
  idle, and takes over at once. This runs in the application's stop hook. It used to be in the
  claim actor's `Terminate`, which ergo does not wait for, so the pool was usually closed first.
  Nodes that died without a clean shutdown are forgotten after two missed idle checks (at least 10
  minutes).

### Consequences

- Good: with a readiness probe every 5 seconds, one idle minute went from 165 queries to the first
  probe's ping only, and then none until the next check.
- Bad: only a single node with `HA_ENABLED=true` turns idle. With two or more, each one has to show
  the others that it is alive. Without `HA_ENABLED` there is no claim round to decide it.
- Bad: a workflow that sleeps or waits for an answer keeps the engine polling until it ends.
- Bad: while idle, `/readyz` does not notice a database outage, and a schema changed by the CLI or
  directly in the database is noticed only at the next check. Changes through the API count as work.

## More Information

`internal/activity` holds the state. ADR numbers 0043 to 0050 belong to other open changes.

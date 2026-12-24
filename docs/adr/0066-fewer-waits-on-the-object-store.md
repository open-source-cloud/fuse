# 0066. Fewer waits on the object store

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Payloads and definitions live in the object store
([ADR-0019](0019-object-store-payload-externalization.md)). With a bucket, each request takes tens of
milliseconds, and the engine made them one after the other: a run of nine steps waited for about 30
requests in a row, listing the packages read one definition at a time, and every trigger of a
node waited while the workflow before it loaded its schema and saved its first journal entries.

## Decision Drivers

- The journal is written before the next step is sent, so a restart does not repeat a finished step
  ([ADR-0018](0018-high-availability-and-clustering.md)).
- A schema saved on one replica is used by the others at once.
- Payloads stay out of the database.

## Considered Options

- Make the same requests, but at the same time where they do not depend on each other, and keep
  definitions in memory.
- Write the journal in the background. Faster, but a crash would repeat steps that had finished.
- Keep small payloads in the database. This undoes ADR-0019.

## Decision Outcome

Chosen option: **the same requests at the same time, and definitions in memory**.

- One journal write, one trace write and one trace read send their requests together, at most 16 at
  once. Payloads are stored before the database transaction opens, so it does not hold a connection
  while it waits.
- Each repository keeps the definitions it read, up to 32 MB. A definition is reused only while its
  database row has the same key and update time. A repository writes the object first and the row
  after it, so a new row never leads to an old object that stays.
- A workflow starts in the first message to its handler and not in `Init`, for which the supervisor
  waits. At most 32 workflows of a node start at once.
- The snapshot and the trace of an ended execution are written at the same time. The final state still
  goes last.

### Consequences

- Good: with 40 ms per request, the foreach example with nine steps went from 1.2 s to 0.5 s, and
  the first list of packages from 1.1 s to 0.1 s. Later lists make no request.
- Good: with the same delay, one node started and finished 100 of those runs in about a second.
- Bad: steps that follow each other still wait for one request each.
- Bad: a definition deleted by hand from the bucket keeps working on a node that has it in memory,
  until it restarts.
- Neutral: a workflow that cannot start stops its own instance. The supervisor no longer gets the
  error, and a start that failed is still retried only through its database row.

## More Information

- `internal/repositories/definition_cache.go`, `internal/repositories/payload_batch.go`,
  `WorkflowHandler.Init` in `internal/actors/workflow_handler.go`

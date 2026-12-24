# 0056. Ended executions are deleted after a retention period

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Every execution stays forever: its row, journal, trace, awakeables, approvals and signals in the
database, and the input and output of each step in the object store
([ADR-0019](0019-object-store-payload-externalization.md)). A busy engine only grows, and personal
data in payloads is kept without a limit.

## Decision Drivers

- An upgrade must not delete anything by itself.
- Nothing that can still be used is deleted: open executions, and results a parent may still read.
- No payload is left behind when a cleanup is interrupted.
- Several replicas, PostgreSQL and MySQL, and an engine that stays idle
  ([ADR-0051](0051-idle-engine-stops-polling-the-database.md)).

## Considered Options

- A cleanup inside the engine.
- A CLI command that the operator schedules.
- Partitions by date, or lifecycle rules of the bucket. Neither knows which executions ended, and the
  two stores would drift apart.

## Decision Outcome

Chosen option: **a cleanup inside the engine**, off by default. It needs no scheduler, which some
platforms do not have.

`EXECUTION_RETENTION` is how long an execution is kept after it ended. `0`, the default, keeps
everything. The minimum is `1h`: an execution that has just ended is still being written, and a queue
that delivers its message again relies on the execution to notice the duplicate
([ADR-0041](0041-queue-triggers.md)). Set it longer than the queue keeps redelivering. The cleanup runs
every `EXECUTION_CLEANUP_INTERVAL` (default `1h`).

An execution is deleted when all of these are true:

- It is `finished`, `error` or `cancelled`, and nothing touched its row for the period. A retry starts
  the period again.
- Its parent, if any, is gone or expired too. A parent that is retried reads the output of its
  sub-workflows.
- None of its sub-workflows is open.

For each one, a transaction locks the row with `SKIP LOCKED`, deletes the objects under
`workflows/{id}/` and `awakeables/{id}/`, then the rows, and commits. Another replica skips a locked
row. If the engine stops or the object store fails halfway, the rows are still there and the next
cleanup finishes the job. One execution that cannot be deleted does not stop the others.

Not deleted: files that nodes saved in the file store (`files/`), because workflows choose those names
and share them, workflow and package definitions, and idempotency keys, which have their own expiry.

While the engine is idle, the cleanup runs only right after an idle check, when the database is awake
anyway.

### Consequences

- Good: the database and the bucket stop growing with the number of executions.
- Good: `ObjectStore` has `DeletePrefix`, which also removes objects of the execution that no row
  points at.
- Bad: a deleted execution is gone from the API and cannot be retried.
- Bad: the S3 access key needs permission to list the bucket. Without it the cleanup logs an error and
  deletes nothing.
- Bad: the memory driver ignores the setting, with a warning at startup.
- Neutral: a node that shut down used to touch the ended executions it had run. It no longer does, or
  every deploy would start their period again.

## More Information

`internal/actors/execution_cleaner.go` and `internal/repositories/*/retention.go`. Both databases pass
the same tests in `internal/repositories/repotest/retention.go`.

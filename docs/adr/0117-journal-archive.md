# 0117. The journal of an old execution moves to the object store

- Status: Accepted
- Date: 2026-12-29
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Since [ADR-0102](0102-small-payloads-in-the-database.md) the journal holds the small inputs and results
of every step. In one production database it took 673 MB of the engine's 717 MB after six days. Hardly
anybody opens an execution of last week, but its journal still takes room in the memory of the database,
which other applications share.

A shorter `EXECUTION_RETENTION` ([ADR-0056](0056-execution-retention.md)) frees that room and loses the
executions. How can the database keep one week and people still read two months?

## Decision Drivers

- Nothing is deleted before a copy of it is stored.
- An old execution reads, retries and replays as before. No new place to look for it.
- PostgreSQL and MySQL, several replicas, and an upgrade that changes nothing by itself.

## Considered Options

- Move the journal of an ended execution to one object, and keep its other rows.
- Move the whole execution to an object, and delete its rows.
- A cold storage class, such as S3 Glacier.

## Decision Outcome

Chosen option: **move only the journal**, off by default.

`EXECUTION_ARCHIVE_AFTER` is how long the journal of an ended execution stays in the database. It must be
shorter than `EXECUTION_RETENTION`, which still says when everything is deleted. With `168h` and `1440h`
an execution is in the database for 7 days, then in the object store until day 60.

The cleanup that deletes expired executions then archives the others. For each one, a transaction locks
the row with `SKIP LOCKED`, writes the entries to `workflows/{id}/journal/archive.json.gz`, saves the last
sequence in `journal_archives`, deletes the entries and commits. If anything fails the entries stay, and
the next cleanup starts again. Payloads that already have an object of their own stay where they are.

`JournalRepository` reads the archive when the rows do not start at the first entry, so everything that
reads a journal works as before. A retry adds rows after the archive, and the period starts again. The
next archive then holds both.

The archive is in the folder of the execution, so `EXECUTION_RETENTION` deletes it with the other payloads.

### Consequences

- Good: the largest table keeps only recent executions. Lists, states, outputs and metadata stay in the
  database, so search and filters work for the whole period.
- Good: the archive has no setup of its own. It uses the bucket the engine already has.
- Bad: opening an archived execution reads and unpacks one object, all of it, also when only the steps
  are asked for.
- Bad: SQL that reads `journal_entries` directly does not see archived entries.
- Bad: a version without this change shows an archived execution without steps. Do not go back to one
  after the archive is on.
- Neutral: MySQL does not give the space of deleted rows back to the disk. New rows use it.

## Pros and Cons of the Options

### Move the whole execution

- Good: no rows at all for old executions.
- Bad: lists, filters, parents and retries would each need a second way to find an execution, for tables
  that are small.

### A cold storage class

- Good: a lower price for each GB.
- Bad: S3 Glacier bills at least 90 days for each object, or 180 in Deep Archive, so deleting on day 60
  saves nothing. Some classes take hours to read.

## More Information

`internal/repositories/journal_archive.go`, `Archive` in `internal/repositories/*/retention.go` and
`internal/actors/execution_cleaner.go`. Both databases pass the tests in
`internal/repositories/repotest/journal_archive.go`.

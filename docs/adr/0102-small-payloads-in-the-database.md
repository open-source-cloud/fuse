# 0102. Small payloads in the database row

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Every input and result of a step is an object in the object store, whatever its size
([ADR-0019](0019-object-store-payload-externalization.md)). A run of three steps that pass a few bytes
each makes 12 writes to the bucket: 5 for the journal, 5 more with the same data for the trace, one for
the snapshot and one for the output. A run of ten steps makes 40. Each write takes tens of
milliseconds, a signed request, and a fee: at US$ 5 per million writes, a million short runs cost US$ 60.

[ADR-0066](0066-fewer-waits-on-the-object-store.md) made these requests at the same time and left out
keeping small payloads in the database, because it undoes ADR-0019. Is that still the right trade?

## Decision Drivers

- More runs per second from one replica, whose limit is its CPU.
- No loss of durability: a step starts only after what came before it is stored.
- The database stays small enough to back up and to keep in memory.
- One version can always go back to the one before it.

## Considered Options

- Keep every payload in the object store.
- Keep a small payload in the row that refers to it, and a large one in the object store.
- Keep small payloads in a table of their own.
- Put all payloads of a run, or of one journal write, in a single object.

## Decision Outcome

Chosen option: **a small payload in its row, a large one in the object store**.

- `journal_entries` gets `input_payload`, `result_payload` and `data_payload`, and `workflows` gets
  `output_payload`. They hold bytes, not a JSON type: the database does not look inside them.
- A payload is in the row or in the object store, never in both. The key column is empty when it is in
  the row.
- The trace is not stored twice. Its header stays, and its steps are built from the journal, which has
  the same inputs, results and times. The snapshot is built from the journal too, as it already was for
  a run that has not ended.
- It comes in two versions. The first one reads both places and writes as before. The next one writes
  small payloads to the row. Going back from the second to the first loses nothing.

### Consequences

- Good: a short run makes no request to the bucket.
- Good: the payload and its row are written together, so a small payload never becomes an orphan.
- Good: with 2 KB in each input and result, one replica ended 248 runs per second on MySQL and 206 on
  PostgreSQL. With the same data in the bucket it was 107 and 105. With 6 KB it was 175 and 162, instead of
  101 and 91.
- Neutral: the limit is 8 KB. With 32 KB in the row the rate was 35% higher than in the bucket, but the
  database used 37% to 94% more CPU for each run and grew by 200 to 260 KB instead of 5 to 7.
- Neutral: trace steps that older versions stored are not read anymore. The journal has them.
- Bad: the database grows by the size of the small payloads, and so do its backups and its log.
- Bad: going back two versions, to one that does not know the columns, shows such steps without data.
  Do not do that.
- Neutral: the trace of a run that is retried by hand now shows the retry as soon as the journal has it.

## Pros and Cons of the Options

### A table of their own

- Good: the hot tables keep small rows.
- Bad: measured with the same load on MySQL, it gave the same rate, but the database used 60% more
  CPU per run and the runs took 45% longer, because each journal write becomes two.

### One object per run or per journal write

- Good: fewer requests than today, and nothing more in the database.
- Bad: one object per run cannot be written until the run ends, so a crash would lose the payloads.
- Bad: one object per journal write still waits for the bucket before each step.

## More Information

- `internal/repositories/journal_payloads.go`, `stepsFromJournal` in the trace repositories

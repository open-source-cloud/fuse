# 0090. Large sets of rows pass between nodes as files

- Status: Proposed
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

A node receives its input and returns its output as values. The engine keeps both in the journal's
object store ([ADR-0019](0019-object-store-payload-externalization.md)), so each node that touches a
list of rows holds all of it in memory and stores another copy. That suits business processes. It
stops at 100,000 rows in `sql/query` and `sql/save-rows`, and at 2,000,000 values in
`fuse/pkg/data`.

Workflows also load reference tables, exports and years of documents. How should FUSE move millions
of rows from a source to a table without the memory of the engine growing with them, and without
repeating or losing rows when a replica stops half way?

## Decision Drivers

- Memory depends on the size of a batch, never on the number of rows.
- A load continues after a crash and gives the same table.
- Rows do not pass through the journal.
- The rows keep the shape of their data model ([ADR-0060](0060-data-models.md)), nested objects and
  lists included.
- Existing workflows do not change.
- The engine stays a single binary built without C.

## Considered Options

- **A file of rows in the object store, named by a small reference**
- **Raise the limits** of the nodes that exist
- **Pages of values**, with a loop in the workflow
- **Streams between nodes**, with both running at the same time

For the format of the file: **gzip JSON Lines**, Parquet or CSV.

## Decision Outcome

A node can write its rows to a file and return a reference to it. The next node reads the file in
batches.

### The reference

```json
{ "file": "tmp/<workflowId>/<execId>.jsonl.gz", "format": "jsonl", "dataModel": "customer@2", "count": 1000000 }
```

- The key is in the `files/` namespace, like every other file a node reads.
- `dataModel` names a fixed version, so a change of the model does not reach a file already written.
- A file is written once and never changed. The reference is returned only after the file is
  complete, so a node that failed half way leaves nothing another node can read.
- The author can give a key to keep the file. Without one it goes under `tmp/<workflowId>/`, and is
  deleted with the execution ([ADR-0056](0056-execution-retention.md)).

### The format

Gzip JSON Lines, one object of the data model per line. It keeps nested objects, needs only the
standard library, and other tools can open it. Parquet is better for analysis and can be added as
another `format` when a node that queries files needs it.

### The object store

Two optional interfaces, found by type assertion as `Sizer` is today: one opens an object for reading
from an offset, the other writes from a reader. S3 uses a multipart upload, the filesystem a temporary
file and a rename. The limit `FILES_MAX_SIZE_MB` protects nodes that hold a whole file, so it does
not apply to these reads. `FILES_MAX_STREAM_SIZE_MB` does. A read opens the file again where it
stopped when the connection to the store drops.

### The nodes

| Node | Change |
| --- | --- |
| `sql/query` | `output: file` writes all rows of the query, read from a cursor |
| `sheet/csv-read` | `output: file`, reading the CSV as a stream |
| `http/download` | Writes to the store without holding the file. `maxBytes` can go past `FILES_MAX_SIZE_MB` |
| `sql/load-rows` | New. Reads a file of rows and saves them by key, in batches |

The author chooses `output: file`. The default stays `values`: a node whose output changes shape by
the number of rows would break mappings on the day the data grows.

`sql/load-rows` follows the rules of `sql/save-rows`: a data model, a key, and a unique index on it.
It differs in two points. Each batch is its own transaction, so readers can see a load in progress. And
when a key appears twice in the file the last row wins, where `sql/save-rows` refuses it: telling them
apart across batches would need all the keys in memory.
A load that must appear all at once stays with `sql/save-rows`, or loads a second table.

### Continuing after a crash

1. A batch ends at 500 rows or 4 MiB of values, whichever comes first.
2. The batch is committed to the customer's database.
3. At most every five seconds, and when the load stops, a mark with the number of rows committed is
   written to the object store. A mark after each batch would wait on the store 20,000 times for
   10,000,000 rows. It belongs to one run of the node, so no run trusts the mark of another file or table.

A run that finds a mark skips those rows. A crash between 2 and 3 repeats the batches since the last mark,
and the key makes that harmless. No table of FUSE is created in the customer's database.

A row that does not fit the model stops the load with its line number. Batches already committed stay.

The node works outside the workflow's worker and runs again when a restart cut it off. Cancelling the
workflow does not stop a load that is running, as with other nodes of this kind.

### Agents

A model that has `sql/query` or `sheet/csv-read` as a tool cannot ask for a file. It could fill the store
or replace files other nodes rely on, and it cannot read a file of rows.

### Acceptance test

The first implementation is done when all of these pass on MySQL and PostgreSQL:

1. A CSV of 10,000,000 rows goes from file to table on a replica limited to 512 MiB of memory. CI
   runs it with 1,000,000 rows. (All of these passed by hand. The run in CI does not exist yet.)
2. Peak memory with 1,000,000 rows is at most 10% above the peak with 200,000.
3. 45,000 documents averaging 18 KB of text, with some much longer, load within the same memory.
4. With two replicas, one is killed with `kill -9` during the load, also between the commit and the
   mark. The other finishes. Count and checksum of the table equal those of the source.
5. The payloads stored for the execution stay under 1 MiB.
6. Running the workflow again leaves the same table.

### Consequences

- Good: the size of a load is bounded by time and disk, not by memory.
- Good: a reference is small, so runs, replays and MCP answers stay readable.
- Good: this is the base for SQL over files, for data split by period and for jobs that run outside
  the engine.
- Bad: a second way to pass rows, which authors have to choose.
- Bad: `foreach`, `data/group` and `data/join` do not read these files. Grouping and joining them
  waits for a node that queries files.
- Bad: an execution replayed after its temporary files are gone cannot start in the middle.
- Bad: skipping to a mark reads the file from its start, since gzip has no index. Reading is much
  faster than saving, so this was accepted.

## Measurements

A prototype outside the engine, on a 4 CPU container with a local MySQL 8.0 and `GOMEMLIMIT=200MiB`.
They show whether memory stays flat. They are not production speeds.

| Case | Rows | Time | Peak memory |
| --- | --- | --- | --- |
| Rows held as values and turned into JSON, as nodes do today | 1,000,000 short rows | 2.9 s | 1,271 MB |
| Same | 45,920 documents, 840 MB | 5.8 s | 4,875 MB |
| Write gzip JSON Lines | 200,000 / 1,000,000 short rows | 0.7 s / 3.5 s | 18 MB / 18 MB |
| Write gzip JSON Lines | 45,920 documents, 107 MB file | 7.5 s | 39 MB |
| Load to MySQL in batches | 1,000,000 short rows | 21 s | 19 MB |
| Load to MySQL, continuing after a stop | the last 26,202 documents | 15 s | 62 MB |

The stop came after a commit and before its mark: 20,044 documents were saved and the mark said
19,718. The second run repeated 326 and the table ended with the 45,920 of the source. Loading the
1,000,000 short rows again from the start left 1,000,000.

Parquet, written with parquet-go and row groups of 32 MiB, was faster to read (0.15 s against 3.5 s
for the short rows) and used more memory to write (99 MB and 217 MB). Its file of documents was
larger, 555 MB, with settings that were not tuned.

Not measured with the prototype: PostgreSQL, S3, a database with network delay, nested lists, two
replicas.

### The nodes

The engine on the same container, with a local S3 server (RustFS) and the target database on MySQL 8.0 or
PostgreSQL 16. The engine kept its own data in the other one. One workflow downloads a CSV, turns it into
a file of rows, creates the table and loads it.

| CSV | CSV to file | Load on MySQL | Load on PostgreSQL | Peak memory of the engine |
| --- | --- | --- | --- | --- |
| 200,000 rows, 16 MB | 1 s | 4.8 s | 4.4 s | 146 MB and 142 MB |
| 1,000,000 rows, 80 MB | 4 s | 25 s | 23 s | 159 MB and 155 MB |
| 10,000,000 rows, 823 MB | 39 s | 293 s | 267 s | 161 MB and 158 MB |
| 45,000 documents averaging 18 KB, nine of 3 MB | 11 s | 26 s | 30 s | 192 MB and 237 MB |

The engine takes about 113 MB when it starts. The last two rows ran with a limit of 512 MiB. Both databases
loaded the two sizes at the top and the 10,000,000 rows at the same time, on the same 4 CPUs. Counts, sums
and lengths in the tables equal those of the CSV.

With two replicas, the one loading 1,000,000 rows was stopped with `kill -9` after about half of them. The
other finished 19 s later on MySQL and 16 s later on PostgreSQL, with the right table. Running the workflow
again left the same table. An execution stored 11 KB of payloads.

Not measured: a database or a bucket with network delay, and buckets of cloud providers.

An upload to S3 that stops this way leaves its parts in the bucket, where they take space and are not
listed as files. A bucket rule that removes incomplete uploads after some days clears them.

## Pros and Cons of the Options

### Raise the limits

- Good: nothing new to learn.
- Bad: memory still grows with the rows, and one workflow can take the replica down with the others.

### Pages of values

- Good: works today with a loop.
- Bad: every page goes through the journal, and the author writes the paging, the continuation and
  the retry.

### Streams between nodes

- Good: no file in the middle.
- Bad: both nodes must run at once and on the same replica, and a crash loses the stream. It goes
  against the journal ([ADR-0010](0010-durable-execution-journal-and-replay.md)).

### Parquet or CSV as the format

- Good: Parquet is typed, compact for repeated values and fast to read by column.
- Bad: Parquet holds a group of rows in memory to write it, and adds a dependency before any node
  needs it.
- Bad: CSV has no types and no nested objects.

## More Information

- Existing pieces: `internal/packages/files`, `pkg/objectstore`,
  `internal/packages/functions/sql`.
- Related: [ADR-0050](0050-deterministic-data-package.md) and ADR-0086, tables from data models,
  which is in another line of work until both meet.

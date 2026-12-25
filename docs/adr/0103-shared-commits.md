# 0103. One commit for the writes of several runs

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A run writes to the database many times: when it is accepted, before and after each step, and at its
end. Each write was a commit of its own, and a commit makes the database flush its log to disk. With
small payloads in the row ([ADR-0102](0102-small-payloads-in-the-database.md)) this is what is left: many
small commits, most of them of different runs at the same moment. How can a replica store the work of
many runs with fewer commits, and lose nothing?

## Decision Drivers

- A step starts only after what came before it is committed. This does not change.
- A run that cannot be stored must not take others down with it.
- The database is shared by all replicas, so what one replica saves there is room for another.
- A run on an idle server must not get slower.

## Considered Options

- Keep one commit for each write.
- Join the writes that wait at the same time in one commit, and answer each caller after it.
- Wait a fixed time, such as 5 ms, to gather more writes.
- Keep new state only in memory, copied to other replicas by messages, and write it later.

## Decision Outcome

Chosen option: **join what waits, and answer after the commit**.

- Each replica has one writer with a few lanes (`DB_WRITE_LANES`, 8 by default). A write that finds a free
  lane is committed at once. While all lanes are busy, writes wait, and the next free lane takes all of
  them in one commit.
- Nothing waits for a timer. On an idle server each write goes alone, as before. The slower the
  database, the more writes share a commit.
- **The number of lanes follows the database.** A commit that takes more than 3 times as long as the
  fastest one of the last minute closes a lane, down to 2. While commits are not slow and writes wait, a
  lane opens again, up to `DB_WRITE_LANES`. So a full database gets fewer and larger commits, and
  replicas need no message between them to give way: all of them see the same slow commits.
- The caller gets its answer after the commit. A crash loses only what nobody was told is stored.
- When the database refuses a commit, for example for a repeated ID, it stored nothing. Each write of
  the group then goes alone, and only the bad one fails.
- When the connection is lost in a commit, nobody knows if it was stored. All callers get the error. The
  journal, the trace and the state of a run are then written again until the database answers, for at
  most half of `HA_LEASE_TIMEOUT` (after that another replica may own the run). Entries that are in the
  journal already are left as they are, so nothing is stored twice. Accepting a run is not repeated: the
  client gets the error.
- It covers the writes that every run makes: accept, journal, trace header and state. Everything else
  writes as before.
- The start of a run got shorter too. It is claimed in the statement that saves it, and the replica that
  accepted it does not read it back.

`DB_WRITE_LANES=0` turns it off.

### Consequences

- Good: with one replica at its CPU limit it ended 299 runs per second instead of 254 on MySQL, and 290
  instead of 243 on PostgreSQL. The database used 32% and 41% less CPU for each run.
- Good: with the database at its CPU limit and two replicas it gave 340 instead of 131 on MySQL, and 449
  instead of 175 on PostgreSQL.
- Good: a restart of the database leaves no run open. Before, a run whose last write failed stayed open
  until its replica restarted.
- Good: fewer connections are in use at the same moment.
- Bad: one slow commit delays the writes that share it. At half of the highest rate, 95% of the runs of
  three steps ended within 181 ms on MySQL and 172 ms on PostgreSQL. Without shared commits it was
  63 ms and 108 ms.
- Bad: a refused write costs one more commit for each write that shared with it.
- Neutral: the gain depends on the database. The faster its disk, the fewer writes wait.

## Pros and Cons of the Options

### A fixed number of lanes

With the database at its limit, 8 lanes gave 215 runs per second on MySQL and 304 on PostgreSQL, and 2
lanes gave 339 and 437. With a free database 8 lanes were better. No fixed number fits both, so the
number follows the database. A limit of 5 or 8 times the fastest commit, or an average of the last
commits, gave less in at least one of the cases than 3 times.

### Wait a fixed time

- Good: larger groups under light load.
- Bad: each step of each run gets slower, also when nothing else runs.

### State only in memory, copied between replicas

- Good: the fewest writes.
- Bad: replicas do not always reach each other: some clouds give them no network between them, and then
  only the database tells who owns a run.
- Bad: a deploy, or a fault that stops all replicas at once, loses steps that were done. A payment would
  be made again.

## More Information

- `internal/repositories/batch_writer.go`, `writes.go` of each driver
- [ADR-0104](0104-how-throughput-grows.md) says what limits a deployment after this.

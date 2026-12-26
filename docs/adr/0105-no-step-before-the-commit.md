# 0105. No step starts before what came before it is stored

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Fuse stores the result of a step and the start of the next one before that next step runs. This is what
lets another replica go on with a run and not lose or invent anything. One case broke it: when the
database was away for longer than the engine tried (15 seconds by default), or refused the write, the
engine logged the error and went on with what it had in memory. If the replica then stopped, steps that
had run were not in the history, and the next replica ran them again without knowing. A run could also
say that it finished and have no history.

With several replicas and a database that can be out of reach, a system has to choose: go on and risk
that two places disagree, or wait. What does Fuse do?

## Decision Drivers

- Runs move money and send messages. A wrong history is worse than a late one.
- The database is the only place that all replicas share. Some platforms give replicas no other way to
  reach each other ([ADR-0065](0065-node-discovery-is-optional-and-only-carries-notices.md)).
- A run must not need a person, or a restart, to go on after an outage.

## Considered Options

- Wait for the database, for as long as it takes.
- Go on from memory and write later, always or as a setting.
- End the run in error when the database is away for too long.

## Decision Outcome

Chosen option: **wait**. Fuse chooses consistency. There is no setting to choose otherwise.

- A run whose write gets no answer waits, with its results in memory, and tries again at least once per
  second. Nothing after that write happens. The wait has no limit; it ends when the engine is stopped.
- What counts as no answer: a lost connection, a timeout, and every refusal that is not about the data
  itself, such as a read-only server in a failover, too many connections or a full disk.
- **Before it writes again, a replica checks that the run is still its own.** One that was silent for
  half of `HA_LEASE_TIMEOUT` may have been taken for dead. It claims the run again. When another
  replica has it, this one drops what it holds and stops.
- The order of the journal is the last guard. An entry with a number that is taken is refused, and an
  instance that finds other entries at its place stops.
- When the database refuses the data of a write, trying again is of no use. The run then ends in error,
  from what is stored, and the steps that have an undo are undone.
- Each replica looks for open runs of its own that nothing runs, every half of `HA_LEASE_TIMEOUT`, and
  starts those that it finds twice in a row. So a run goes on after an outage without a restart.
- The starts of the items of a loop are stored before any of them runs. A loop that was interrupted goes
  on with the items that did not finish. It used to start over.

### Consequences

- Good: in the tests, a database that was killed for 45 seconds under load left no run open, lost none,
  and no step ran before its time. The numbers are in [Capacity](../CAPACITY.md).
- Good: the history of a finished run is complete.
- Bad: while the database is away nothing moves, not even runs whose steps do not need it. New requests
  get an error, and the client has to send them again.
- Bad: a step whose result was only in memory runs again when its replica stops in the outage. Its key
  is the same ([ADR-0106](0106-step-keys.md)).
- Bad: an error of the database that never passes and is not known to be about the data, such as a missing
  permission, makes runs wait instead of fail. The log says so every 30 seconds.
- Neutral: a replica that was frozen for longer than the lease in the moment between the check and the
  write can still replace a large payload in the bucket, which has no such order. The database refuses its
  journal entry. Payloads that stay in the row are not affected.

## Pros and Cons of the Options

### Go on from memory

- Good: runs go on while the database is away, and each step is faster.
- Bad: a replica that stops loses what it did. After a deploy, or a fault that stops all replicas, a payment
  would be made again, and nothing would show that it was made before.
- Bad: as a setting, it would make the same workflow safe on one server and unsafe on another. Most
  of the speed came from sharing commits ([ADR-0103](0103-shared-commits.md)), which gives nothing up.

### End the run in error

- Good: a clear end.
- Bad: that end cannot be stored either while the database is away, and a short outage would fail every run
  that was in progress.

## More Information

- `internal/actors/workflow_store.go`, `internal/actors/open_run_watch.go`, `internal/repositories/unavailable.go`
- [What Fuse guarantees](../GUARANTEES.md) says it for people who use Fuse.

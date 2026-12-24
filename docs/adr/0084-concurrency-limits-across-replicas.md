# 0084. Concurrency limits of workflows across replicas

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A schema can say that at most N of its executions run at once, for each value of a key such as the
customer. [ADR-0016](0016-concurrency-and-rate-limiting.md) counts them in the memory of each process,
so two replicas allow twice as many. The executions that wait live only in memory too: a restart
loses them, and the order in which they get a slot is a matter of luck.

## Decision Drivers

- One limit for all replicas, separate for each key value.
- First in, first out for each key value, and a key with many executions does not hold back another.
- A replica that dies blocks no slot, and loses no execution that waits.
- One replica keeps working with no extra service. An engine without work lets its database sleep
  ([ADR-0051](0051-idle-engine-stops-polling-the-database.md)).

## Considered Options

- Slots in the database, owned by the workflow.
- Slots in the database, owned by the replica, with a lease to renew.
- Counters in Redis or etcd.
- One replica elected to hand out the slots.

## Decision Outcome

Chosen option: **slots in the database, owned by the workflow**.

- `concurrency_groups` has a row for each schema and key value. `concurrency_slots` has a row for each
  execution that runs or waits; without `acquired_at` it waits. Every change locks the row of the
  group first, so replicas take turns for one key value and not for the others.
- Only slots of open executions count. An execution that ended no longer counts, even when its
  replica died before it removed the slot. One that was cut off keeps its slot and goes on where the
  claim sweep takes it ([ADR-0018](0018-high-availability-and-clustering.md)), so no lease of its own
  is needed.
- The workflow asks for its slot when it starts. If the group is full, its instance stops, and the
  execution stays saved as `untriggered`, with its trigger input in the journal. The claim sweep
  leaves it alone. Asking again gives the same slot, so an execution that another replica starts
  after a crash counts once.
- Each replica has a queue actor. It gives free slots to the executions that waited longest, claims
  them and starts them. It works at once when a slot is freed on its replica, and otherwise every
  `CONCURRENCY_POLL_INTERVAL` while there is work.
- A manual retry, and an execution that already ran before a restart, are counted without waiting.
- Without a database the same rules live in memory.

The concurrency and rate limits of functions stay in each process as ADR-0016 describes. No package or
API can set them today.

### Consequences

- Good: the limit holds with any number of replicas, and the queue survives restarts.
- Good: no new service, and no lease to tune.
- Bad: each execution under a limit adds a few short transactions. Workflows without
  `concurrency` pay nothing.
- Bad: a very busy key value makes replicas wait for each other on one row.
- Bad: an execution that waits shows as `untriggered`, the same status as one about to start.
- Neutral: an execution that sleeps or waits for an approval holds its slot.

## Pros and Cons of the Options

### Slots owned by the replica, with a lease

- Good: a common pattern for locks.
- Bad: a slow replica that misses a renewal passes the limit, and the slot must still move with the
  execution when another replica takes it over.

### Redis or etcd

- Good: fast counters.
- Bad: another service to run, and its state can disagree with the executions in the database.

### One elected replica

- Good: no locks on groups.
- Bad: needs an election, and nothing starts while it changes.

## More Information

- Code: `internal/repositories/slot.go` and its MySQL and PostgreSQL versions,
  `internal/actors/workflow_slot.go`, `internal/actors/concurrency_queue.go`.
- Usage: [API.md](../API.md#limit-simultaneous-runs).

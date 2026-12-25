# 0104. More replicas until the database is full, then more databases

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

After [ADR-0102](0102-small-payloads-in-the-database.md) and [ADR-0103](0103-shared-commits.md) a run of
three steps costs few milliseconds of CPU in Fuse and in the database, and no request to the bucket. What
limits a deployment now, how does it grow, and should Fuse watch the database and slow down by itself?

## Decision Drivers

- Losing a step that was done is not acceptable.
- One database that people know how to run is a feature.
- Do not build what no measurement asks for.

## Considered Options

- More replicas on one database, with the write lanes as the limit of each replica.
- A controller that slows down new runs when the database is full.
- Shards inside Fuse: each shard of runs belongs to one replica.
- Several deployments, each with its database, behind one address.

## Decision Outcome

Chosen option: **more replicas on one database, and several databases when one is full**.

- A replica is limited by its CPU. Add replicas until the database is at about 70% of its CPU or its
  disk is busy. Then a larger database comes first.
- The writer of each replica is the load control. It makes fewer and larger commits when they get slow
  (ADR-0103), which raised the rate of a full database by 48% to 58% over a fixed number of lanes.
- No control of new runs for now. They wait in memory and in the database, and nothing measured was
  lost or failed because of it. Limits by workflow exist already.
- Past the largest database, run several deployments and split the workflows between them by customer or
  by workflow. They share nothing, so they grow in a straight line.

### Consequences

- Good: no new part to run, and any replica can take any run.
- Bad: one database is a ceiling for one deployment.
- Neutral: PostgreSQL notices take a lock that all commits share. Since v0.37.0 only a run that was
  released sends one, so they are not on the path of each step.

## How other engines do it

| Engine | Where the state is | Unit of growth | What they publish |
| --- | --- | --- | --- |
| Temporal | Cassandra, PostgreSQL or MySQL | History shards. Each one makes one database operation at a time, and their number is fixed when the cluster is created | The wait for a shard should stay under 5 ms |
| DBOS | PostgreSQL | One PostgreSQL, then several | One write for each step and two for each workflow, and about 1,000 steps or workflows per second for each vCPU of PostgreSQL |
| Fuse | PostgreSQL or MySQL | Replicas, then several databases | See [CAPACITY.md](../CAPACITY.md) |

- Temporal keeps payloads in the database, up to 2 MB each, and offers an object store for larger ones.
  With ADR-0102 Fuse does the same, with a lower limit.
- DBOS also found that PostgreSQL notices limited it to 2,900 writes per second until it changed them.
- Temporal's shards make sense when the database is spread over many machines, as Cassandra is. With one
  PostgreSQL or MySQL they add a part that has to move between replicas and give nothing back.

These are numbers of others, on other machines. They are here for the design, not to compare speed.

## More Information

- [Temporal server](https://docs.temporal.io/temporal-service/temporal-server),
  [scaling Temporal](https://temporal.io/blog/scaling-temporal-the-basics)
- [DBOS architecture](https://docs.dbos.dev/architecture),
  [DBOS on PostgreSQL throughput](https://www.dbos.dev/blog/benchmarking-workflow-execution-scalability-on-postgres),
  [DBOS on LISTEN and NOTIFY](https://www.dbos.dev/blog/postgres-listen-notify-scalability)

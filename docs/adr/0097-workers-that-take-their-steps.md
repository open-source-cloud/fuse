# 0097. Workers that take their steps

- Status: Proposed
- Date: 2026-12-25
- Deciders: FUSE maintainers

## Context and Problem Statement

With [ADR-0037](0037-package-workers-over-http.md) a package can run in its own service, and the engine calls
it. So the service needs an address that the engine reaches. A program inside the network of a company, next
to its database or ERP, has none, and opening a port in a firewall is often not allowed. The engine also
decides when the service works and how much at once. How can a program outside the engine do steps on its own
terms, without being reachable? Issue [#110](https://github.com/open-source-cloud/fuse/issues/110) asked for
this as a remote node protocol.

## Decision Drivers

- The program only makes requests to the engine, over plain HTTP, in any language.
- No step is lost when a worker or a replica dies, and no result counts twice.
- Any replica can answer any worker, without a load balancer that keeps sessions.
- A key left in the network of somebody else gives away as little as possible.
- Whoever builds a workflow sees the same step, and ADR-0037 goes on as it is.

## Considered Options

- **A. A request that waits, with a lease on each step, over HTTP** (chosen).
- **B. An open connection** (WebSocket or gRPC stream) through which the engine sends steps.
- **C. Workers read a queue** (the database, SQS, Redis) directly.
- **D. A tunnel** from the network of the worker, with the calls of ADR-0037 through it.

## Decision Outcome

Chosen: **A.** A function declares `"transport": "pull"`. The engine stores each of its steps in a table, and a
worker takes steps with `POST /v1/worker/take`, then sends the result. The protocol and its limits are in
[Workers](../WORKERS.md).

- **Lease.** A worker has a step for a time, 1 minute by default, and extends it with heartbeats. When the lease
  ends another worker may take the step. Each take makes a new lease token, and the engine accepts only the
  newest one.
- **At least once.** A worker can die after its work and before its answer, so a step may be done twice. The
  engine cannot prevent that, so it says so and gives an `execId` that stays the same in every try.
- **Results.** The end of the task and the durable signal for the workflow (#103) are saved in one transaction.
  A repeated result gets `200` and changes nothing. A late one counts while nobody else took the step,
  because the work is done and doing it again costs more.
- **Steps that nobody finishes.** A step fails after three workers took it without an answer, or after 24 hours
  without a worker. Both can be changed. A workflow that waits forever is worse than one that fails with a
  clear message.
- **Timeouts and retries.** Those of the node apply. The timeout runs for each try and includes the wait for a
  worker. A retry is a new task with the same `execId`.
- **How much at once.** The worker decides: it asks for as many steps as it can start.
- **Several replicas.** Rows are taken with `SKIP LOCKED`, so two replicas never give out the same step. A
  replica that stores a step tells the others (ADR-0065). Without a cluster they look again within a second.
- **Keys.** The new scope `worker` allows only these calls, and only for the packages that the key lists. The
  list is a child table, `api_key_packages`.
- **Secrets.** The stored input has the name of a secret, not its value. The engine reads the value when a
  worker takes the step.
- **Files.** A worker can only save a file under a key that is in the input of the step. Otherwise it could
  replace the file of another workflow.

### Consequences

- Good: a step can run behind a firewall with nothing open, at the pace of the program that does it.
- Good: a worker can be stopped, moved or scaled without telling the engine.
- Bad: a connected worker asks all the time, so an idle engine (ADR-0051) and its database do not sleep.
- Bad: a step needs a few writes to the database more than a call of ADR-0037.
- Neutral: a worker cannot download a file from the engine, and only Go has an SDK for workers. Both can come
  later without changing the protocol.

## Pros and Cons of the Options

### A. A request that waits, with a lease

- Good: works through proxies and firewalls that let HTTPS out, and with `curl`.
- Good: no state in the engine for each worker.
- Bad: heartbeats, and up to a second of delay when replicas do not know each other.

### B. An open connection

- Good: a step arrives at once, and a lost worker is noticed at once.
- Bad: harder to write in every language, and platforms and proxies cut long connections.
- Bad: a step belongs to the replica that has the connection.

### C. Workers read a queue

- Good: simple and fast.
- Bad: every worker needs access to the database or broker of the engine, with all that is in it.

### D. A tunnel

- Good: no change in the engine.
- Bad: one more thing to run and secure at each customer, and it opens a way in, which is what they refuse.
- Bad: the engine still decides when the program works.

## More Information

- [Workers](../WORKERS.md), and [`examples/worker`](../../examples/worker/README.md).
- Code: `internal/workertask`, `internal/services/worker_task_service.go`,
  `internal/handlers/worker_take.go`, `internal/handlers/worker_task.go` and `pkg/fuse/worker.go`.
- Related: [ADR-0034](0034-api-keys-for-the-http-api.md) for the keys,
  [ADR-0071](0071-the-engine-runs-the-slow-tools-of-an-agent.md) for agents, which can use these functions.

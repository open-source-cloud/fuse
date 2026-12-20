# 0041. Queue and pub/sub triggers

- Status: Accepted
- Date: 2026-12-18
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Many systems publish work to a queue or a topic instead of calling an HTTP endpoint. Today a
team has to run its own consumer that calls `POST /v1/workflows/trigger` for each message, and
that consumer has to solve acking, retries and duplicates itself. Issue #139 asks for a native
`queue` trigger next to `http`, `cron`, `webhook` and `event` ([ADR-0004](0004-multi-trigger-workflow-initiation.md)),
starting with AWS SQS, GCP Pub/Sub and Azure Service Bus.

## Decision Drivers

- A message must not be lost: ack only after the workflow exists ([ADR-0010](0010-durable-execution-journal-and-replay.md)).
- A redelivered message must not start a second run, even when another replica receives it.
- Several replicas consume the same queue in HA ([ADR-0018](0018-high-availability-and-clustering.md)) without a
  coordinator; Laravel Cloud replicas cannot talk to each other.
- Bounded work per trigger, so one busy queue does not starve the node ([ADR-0016](0016-concurrency-and-rate-limiting.md)).
- Schema changes apply without a restart.

## Considered Options

- **A. Pull consumers inside the engine**, one per schema with a queue trigger, on every replica,
  using the official SDKs.
- **B. Push only**: brokers deliver over HTTP to a webhook trigger (SNS to HTTPS, Pub/Sub push,
  Event Grid).
- **C. A separate consumer service** (or worker package) that calls the HTTP API.

## Decision Outcome

Chosen option: **A**, with B still available through the webhook trigger. Pull works with SQS
and Service Bus queues, which have no push, needs no public URL, and gives backpressure for free.

- `triggerConfig.type = "queue"` with `queue.driver` (`sqs`, `pubsub`, `servicebus`), the queue
  or subscription, and an optional `credential` ([ADR-0031](0031-settings-secrets-and-environments.md)).
  Without a credential each SDK uses its default chain (instance role, workload identity, env).
- A `QueueTrigger` actor runs one consumer per schema on each replica. Brokers already spread
  messages across competing consumers, so no leader election is needed.
- Per message: the workflow id is a UUIDv5 of the schema id and the message id (a SHA-256 of
  the body when the broker gives no id), so every replica and every redelivery names the same
  workflow. A message whose workflow already exists is acked without a trigger. Otherwise the
  trigger is sent and the consumer acks only when the workflow row exists (it is saved before
  the first node runs). If it is not saved within 30 seconds the message is left for
  redelivery. A redelivery on the same replica does not send the trigger again while the first
  one is still queued (up to 10 minutes), and the supervisor drops a trigger for a workflow it
  already runs or holds a concurrency slot for. Two replicas that start the same id at once are
  settled by the workflow claim ([ADR-0018](0018-high-availability-and-clustering.md)): only the
  node that wins the claim runs it.
- The in-memory idempotency store ([ADR-0017](0017-idempotency-check-and-set.md)) is not used
  here: it is per process, so it cannot stop a duplicate across replicas.
- `concurrency` (default 4) caps messages in flight per trigger per replica. A schema
  concurrency limit holds new runs back, which holds acks back, which slows the consumer.
- Every 30 seconds the actor reloads queue triggers and starts, restarts or stops consumers.
  A broker error restarts that consumer with backoff.
- The trigger input is the message: `body` (decoded when it is JSON), `attributes`,
  `messageId`, `publishedAt`, `deliveryCount`, `driver`.

### Consequences

- Good: at-least-once delivery with exactly one run per message id; works in HA with no new
  infrastructure; dead lettering stays with the broker.
- Bad: the engine binary carries the AWS, Google and Azure SDKs. If size matters these drivers
  can move to a worker package ([ADR-0037](0037-package-workers-over-http.md)).
- Bad: a message id is used once per schema. A producer that sends two messages with the same
  id (or two identical bodies when the broker gives no id) gets one run.
- Bad: the consumer holds a message for up to 30 seconds while the workflow is saved, so the
  SQS visibility timeout (or Service Bus lock duration) must be longer than that, or another
  replica receives the message meanwhile. That replica then waits on the same workflow id.
- Bad: a credential rotation is picked up only when the schema changes or the engine restarts.
- Neutral: Pub/Sub push, NATS, RabbitMQ and Kafka are follow-ups; push already works through a
  webhook trigger.

## More Information

- Code: `internal/queue` (drivers), `internal/actors/queue_trigger.go`.
- Docs: `docs/triggers/queue.md`.
- Depends on the trigger input fix in #152, which delivers trigger input to the trigger node.

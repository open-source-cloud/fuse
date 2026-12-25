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
  Without a credential a trigger is refused unless the server sets
  `CLOUD_ALLOW_AMBIENT_CREDENTIALS` (shared with the cloud packages): the default chain is the
  engine's own identity. With it on, a trigger without a credential may not set `endpoint`, and
  its SQS queue URL and Service Bus namespace must be the provider's own domains, so the token
  only reaches the provider.
- A `QueueTrigger` actor runs one consumer per schema on each replica. Brokers already spread
  messages across competing consumers, so no leader election is needed.
- Per message: the workflow id is a UUIDv5 of the schema id and the message id (a SHA-256 of
  the body when the broker gives no id), so every replica and every redelivery names the same
  workflow. A message whose workflow already exists is acked without a trigger. Otherwise the
  trigger is sent and the consumer acks only when the workflow row exists (it is saved before
  the first node runs). If it is not saved within 30 seconds the message is left for
  redelivery, and the redelivery sends the trigger again. The supervisor drops a trigger for a
  workflow it already runs, holds a concurrency slot for or is still retrying behind the
  concurrency limit, so a resend never takes a second slot, and a trigger it gave up on is
  simply sent again. Two replicas that start the same id at once are settled in the database:
  a new workflow is created insert-only (`WorkflowRepository.Create`), so the second insert
  stops its instance instead of overwriting the first, and the workflow claim
  ([ADR-0018](0018-high-availability-and-clustering.md)) keeps a single owner after that. This
  needs a shared database (Postgres or MySQL) in HA.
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

## Update 2026-12-24: Kafka, RabbitMQ and NATS JetStream

Three more drivers, `kafka` (franz-go), `rabbitmq` (amqp091-go) and `nats` (nats.go), use the same
consumer interface and the same rule: ack only when the workflow is saved.

- They have no cloud identity to fall back to, so a trigger without a credential just connects
  without one. A user or password in the endpoint is refused.
- Kafka and NATS give a message a position, not an id. The id is the topic or stream, the position and
  the time of the message, since positions start again when a topic is created again.
- Kafka has no ack or return of a single message. A failed message is tried again in place and the
  position is committed after the whole batch, so a message that never works stops its partition.
  Skipping it would lose it without a trace.
- A new Kafka group starts at the end of the topic, and that position is committed before the first
  read. Starting at the beginning would run a workflow for every message the topic still holds.
- RabbitMQ hands back a returned message at once, so a failed message is kept and tried again. One
  without a `messageId` gets a random id. A hash of the body, as for the other drivers, would drop
  the second of two equal messages.

## Update 2026-12-24: signed Pub/Sub push

A `webhook` trigger takes Pub/Sub push with `verify.type` `google` and `format` `pubsub`.

- The token is checked with Google's own library, and then the e-mail of the service account. Any Google
  customer can get a token for any audience, so the audience alone proves nothing. Both are required.
- The message id gives the workflow id, as in the pull drivers, so a repeated push starts nothing. The
  answer waits up to 5 seconds for the workflow to be saved, below the 10 seconds Pub/Sub gives by default.
- SNS and Event Grid sign in other ways and stay as plain webhooks.

## More Information

- Code: `internal/queue` (drivers), `internal/actors/queue_trigger.go`.
- Docs: `docs/triggers/queue.md` and one page per provider (`docs/triggers/queue-*.md`).
- Depends on the trigger input fix in #152, which delivers trigger input to the trigger node.

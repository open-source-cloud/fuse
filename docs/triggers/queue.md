# Queue triggers

A schema with a `queue` trigger starts one workflow for each message on a queue or a message broker.
The design is in [ADR-0041](../adr/0041-queue-triggers.md).

| Provider | `driver` | Page |
| --- | --- | --- |
| Amazon SQS | `sqs` | [Amazon SQS](queue-sqs.md) |
| Google Cloud Pub/Sub | `pubsub` | [Pub/Sub](queue-pubsub.md), pull or push |
| Azure Service Bus | `servicebus` | [Service Bus](queue-servicebus.md) |
| Kafka | `kafka` | [Kafka](queue-kafka.md) |
| RabbitMQ | `rabbitmq` | [RabbitMQ](queue-rabbitmq.md) |
| NATS JetStream | `nats` | [NATS](queue-nats.md) |

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "sqs",
    "queue": "https://sqs.us-east-1.amazonaws.com/123456789012/orders",
    "region": "us-east-1",
    "credential": "aws-orders",
    "environment": "production",
    "concurrency": 8
  }
}
```

## Fields every driver shares

| Field | Meaning |
| --- | --- |
| `driver` | `sqs`, `pubsub`, `servicebus`, `kafka`, `rabbitmq` or `nats` |
| `queue`, `subscription` | What to read from. Each provider page says what they hold |
| `endpoint` | Address of the Kafka, RabbitMQ or NATS servers (required for them). For the cloud services, another endpoint such as LocalStack or an emulator, which needs `credential` |
| `credential` | Id of the credential with the provider's keys. Each provider page lists its fields. Required for the cloud services unless the server allows ambient credentials |
| `environment` | Secret and credential environment for the runs |
| `concurrency` | Messages handled at once by this trigger on each replica (default 4, max 100) |

## Ambient credentials

A cloud trigger without `credential` is not started by default: the server's own cloud identity belongs
to the engine, and every schema author would share it, reading and deleting messages on any queue
the host can reach. Set `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true` (the same switch as the cloud
packages) only on a server where everyone who can save a schema may use that identity
([setup on AWS](../DEPLOYMENT.md#running-on-aws-with-a-role)). The SDKs
then use their normal chain: IAM roles and `AWS_*` variables, Google Application Default
Credentials, or `DefaultAzureCredential` with `namespace`. Even then, a trigger without
`credential` may not set `endpoint`, its SQS `queue` must be an `https://...amazonaws.com` URL and
its `namespace` a Service Bus domain (`*.servicebus.windows.net` and the sovereign clouds), so the
identity's token only goes to the provider. A Pub/Sub trigger may run without `credential` against
the emulator the server sets with `PUBSUB_EMULATOR_HOST`. A trigger that is refused is logged with
its schema id and retried on the next resync.

## Trigger input

| Field | Meaning |
| --- | --- |
| `body` | The message body, decoded when it is JSON, otherwise text |
| `attributes` | SQS message attributes, Pub/Sub attributes, Service Bus application properties, or the headers of a Kafka, RabbitMQ or NATS message |
| `messageId` | The broker's message id |
| `publishedAt` | When the broker received the message (RFC 3339) |
| `deliveryCount` | How many times it was delivered (Pub/Sub sets it only with a dead letter policy, RabbitMQ counts exactly only on quorum queues, and it is 0 on Kafka) |
| `driver` | The driver name |

Map fields from the trigger node as usual, for example
`{"source": "flow", "variable": "start.body.orderId", "mapTo": "orderId"}`.

## Delivery

- The message is acked only after the workflow is saved, before its first node runs. A failure
  in the workflow does not put the message back; use error edges and retries for that.
- If the workflow is not saved within 30 seconds (for example when the schema's concurrency
  limit is full) the message goes back to the queue and comes again later.
- A redelivered message never starts a second run, on any replica: the workflow id is derived
  from the schema id and the message id (or a hash of the body when the broker gives no id), and
  a message whose workflow already exists is acked without a new run. A message id is therefore
  used once per schema.
- Across replicas this relies on the shared database: run queue triggers in HA only with the
  Postgres or MySQL driver, not the in-memory repositories.
- Every replica consumes; the broker spreads messages across them.
- A failed ack or nack is logged with the schema id; the broker then redelivers the message and
  it is acked without a second run.
- New, changed and deleted schemas are picked up within 30 seconds. A changed credential value is
  picked up when the schema changes or the engine restarts.
- The engine holds a message for up to 30 seconds while the workflow is saved, so set the visibility
  timeout, lock duration or ack wait to 60 seconds or more where the provider has one.
- Dead lettering is the broker's job. Each provider page says what to configure so a message that
  keeps failing stops coming back.

## Push delivery

A Pub/Sub push subscription can post to a `webhook` trigger instead of being pulled. See
[push delivery](queue-pubsub.md#push-delivery).

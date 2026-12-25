# Queue triggers

A schema with a `queue` trigger starts one workflow for each message on an AWS SQS queue, a GCP
Pub/Sub subscription, an Azure Service Bus queue or topic subscription, a Kafka topic, a RabbitMQ
queue or a NATS JetStream consumer. The design is in
[ADR-0041](../adr/0041-queue-triggers.md).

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

## Fields

| Field | Drivers | Meaning |
| --- | --- | --- |
| `driver` | all | `sqs`, `pubsub`, `servicebus`, `kafka`, `rabbitmq` or `nats` |
| `queue` | all but pubsub | SQS queue URL; Service Bus queue, or topic when `subscription` is set; Kafka topic; RabbitMQ queue; NATS stream |
| `subscription` | all but sqs, rabbitmq | Pub/Sub subscription id; Service Bus topic subscription; Kafka consumer group; NATS durable consumer |
| `project` | pubsub | GCP project id |
| `region` | sqs | AWS region (default from the environment) |
| `namespace` | servicebus | `<name>.servicebus.windows.net`, used when there is no connection string |
| `endpoint` | all | Address of the Kafka, RabbitMQ or NATS servers (required, see [below](#kafka-rabbitmq-and-nats)). For the cloud services, another endpoint such as LocalStack or an emulator, which needs `credential` |
| `credential` | all | Credential id with the keys below. Required for the cloud services unless the server allows ambient credentials |
| `environment` | all | Secret and credential environment for the runs |
| `concurrency` | all | Messages handled at once by this trigger on each replica (default 4, max 100) |

Credential fields by driver:

| Driver | Fields |
| --- | --- |
| `sqs` | `accessKeyId`, `secretAccessKey`, `sessionToken` (optional) |
| `pubsub` | `serviceAccountJson` |
| `servicebus` | `connectionString` |
| `kafka` | `username`, `password`, `mechanism` (`PLAIN` by default, `SCRAM-SHA-256` or `SCRAM-SHA-512`) |
| `rabbitmq` | `username`, `password` |
| `nats` | `username` and `password`, or `token`, or `creds` (the content of a `.creds` file) |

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

## Kafka, RabbitMQ and NATS

| Driver | `endpoint` |
| --- | --- |
| `kafka` | `host1:9092,host2:9092`, with `tls://` in front to use TLS |
| `rabbitmq` | `amqp://host:5672/vhost`, or `amqps://` for TLS |
| `nats` | `nats://host1:4222,nats://host2:4222`, or `tls://` |

```json
"queue": {
  "driver": "kafka",
  "endpoint": "tls://kafka-1.example.com:9093,kafka-2.example.com:9093",
  "queue": "orders",
  "subscription": "fuse-orders",
  "credential": "kafka-orders"
}
```

A user and password in the address are refused, because the schema would keep them. TLS checks the
certificate against the public authorities and the ones installed on the host.

- **Kafka** keeps one position per partition, not an ack per message. Fuse takes up to `concurrency`
  messages, waits until each one has its workflow and commits. A message that cannot start its
  workflow is tried again in place, and holds back the ones behind it. A new group starts with the
  messages that arrive after the trigger, not with the ones the topic already holds; to read those,
  create the group at the beginning with the Kafka tools first. Use one group per schema. The key of
  a message is in `attributes.kafka_key`.
- **RabbitMQ**: the queue must exist. A message that cannot start its workflow is tried again in
  place, and goes back to the queue when the engine stops. Set `messageId` when you publish: a
  message without one gets a new id on every delivery, so a lost ack can start a second run. The
  routing key is in `attributes.amqp_routing_key`.
- **NATS**: the stream and the durable pull consumer must exist, with explicit acks. Set the ack wait
  to 60 seconds or more. The subject is in `attributes.nats_subject`. Core NATS without JetStream
  keeps no messages, so it is not supported.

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
  used once per schema. SQS and Pub/Sub assign the id; a Service Bus `MessageId` is set by the
  sender, so two messages sent with the same `MessageId` start one run, and so do two identical
  bodies sent without one.
- Across replicas this relies on the shared database: run queue triggers in HA only with the
  Postgres or MySQL driver, not the in-memory repositories.
- Every replica consumes; the broker spreads messages across them.
- The engine holds a message for up to 30 seconds while the workflow is saved. Set the SQS
  visibility timeout and the Service Bus lock duration above that (60 seconds or more); the
  Pub/Sub client extends the ack deadline on its own.
- Dead lettering is the broker's job. Configure one so a message that keeps failing stops
  coming back: a redrive policy with `maxReceiveCount` (SQS), a dead letter topic with max
  delivery attempts (Pub/Sub), max delivery count (Service Bus, default 10) or max deliver (NATS).
- A failed ack or nack is logged with the schema id; the broker then redelivers the message and
  it is acked without a second run.
- New, changed and deleted schemas are picked up within 30 seconds. A changed credential value is
  picked up when the schema changes or the engine restarts.

## Push delivery

A Pub/Sub push subscription can post to a `webhook` trigger instead, so nothing has to keep a
connection open:

```json
"triggerConfig": {
  "type": "webhook",
  "webhook": {
    "path": "/hooks/orders",
    "format": "pubsub",
    "verify": {
      "type": "google",
      "audience": "https://fuse.example.com/v1/hooks/orders",
      "serviceAccount": "push@acme.iam.gserviceaccount.com"
    }
  }
}
```

- Create the subscription with authentication on, for that service account. `audience` is the push
  endpoint unless you set another one there. Fuse checks the signature, the expiry, the audience and
  the account of the token.
- With `format` the workflow gets the [same input](#trigger-input) as from a queue trigger, and a
  message that comes again does not start a second run.
- Fuse answers 200 when the workflow is saved, within 5 seconds, and 503 otherwise. Pub/Sub then sends
  the message again.
- `verify` and `format` work alone too: `google` also covers Cloud Scheduler and Cloud Tasks.

SNS HTTPS subscriptions and Event Grid can post to a `webhook` trigger as well, without these checks.

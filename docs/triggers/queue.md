# Queue triggers

A schema with a `queue` trigger starts one workflow for each message on an AWS SQS queue, a GCP
Pub/Sub subscription or an Azure Service Bus queue or topic subscription. The design is in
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
| `driver` | all | `sqs`, `pubsub` or `servicebus` |
| `queue` | sqs, servicebus | SQS queue URL; Service Bus queue, or topic when `subscription` is set |
| `subscription` | pubsub, servicebus | Pub/Sub subscription id; Service Bus topic subscription |
| `project` | pubsub | GCP project id |
| `region` | sqs | AWS region (default from the environment) |
| `namespace` | servicebus | `<name>.servicebus.windows.net`, used when there is no connection string |
| `endpoint` | all | Override the service endpoint, for LocalStack or an emulator. Needs `credential` |
| `credential` | all | Credential id with the keys below. Required unless the server allows ambient credentials |
| `environment` | all | Secret and credential environment for the runs |
| `concurrency` | all | Messages handled at once by this trigger on each replica (default 4, max 100) |

Credential fields by driver:

| Driver | Fields |
| --- | --- |
| `sqs` | `accessKeyId`, `secretAccessKey`, `sessionToken` (optional) |
| `pubsub` | `serviceAccountJson` |
| `servicebus` | `connectionString` |

A trigger without `credential` is not started by default: the server's own cloud identity belongs
to the engine, and every schema author would share it, reading and deleting messages on any queue
the host can reach. Set `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true` (the same switch as the cloud
packages) only on a server where everyone who can save a schema may use that identity. The SDKs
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
| `attributes` | SQS message attributes, Pub/Sub attributes or Service Bus application properties |
| `messageId` | The broker's message id |
| `publishedAt` | When the broker received the message (RFC 3339) |
| `deliveryCount` | How many times it was delivered (Pub/Sub sets it only with a dead letter policy) |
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
  delivery attempts (Pub/Sub) or max delivery count (Service Bus, default 10).
- A failed ack or nack is logged with the schema id; the broker then redelivers the message and
  it is acked without a second run.
- New, changed and deleted schemas are picked up within 30 seconds. A changed credential value is
  picked up when the schema changes or the engine restarts.

## Push delivery

Pub/Sub push, SNS HTTPS subscriptions and Event Grid can post to a `webhook` trigger instead.

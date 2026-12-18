# Queue triggers

A schema with a `queue` trigger starts one workflow for each message on an AWS SQS queue, a GCP
Pub/Sub subscription or an Azure Service Bus queue or topic subscription. The design is in
[ADR-0040](../adr/0040-queue-triggers.md).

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
| `endpoint` | all | Override the service endpoint, for LocalStack or an emulator |
| `credential` | all | Credential id with the keys below; empty uses the SDK default chain |
| `environment` | all | Secret and credential environment for the runs |
| `concurrency` | all | Messages handled at once by this trigger on each replica (default 4, max 100) |

Credential fields by driver:

| Driver | Fields |
| --- | --- |
| `sqs` | `accessKeyId`, `secretAccessKey`, `sessionToken` (optional) |
| `pubsub` | `serviceAccountJson` |
| `servicebus` | `connectionString` |

Without `credential` the SDKs use their normal chain: IAM roles and `AWS_*` variables, Google
Application Default Credentials, or `DefaultAzureCredential` with `namespace`. `PUBSUB_EMULATOR_HOST`
works too.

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
- A redelivered message never starts a second run: the message id is an idempotency key for 24
  hours and the retry reuses the same workflow id.
- Every replica consumes; the broker spreads messages across them.
- Dead lettering is the broker's job: set a redrive policy (SQS), a dead letter topic (Pub/Sub)
  or max delivery count (Service Bus).
- New, changed and deleted schemas are picked up within 30 seconds. A changed credential value is
  picked up when the schema changes or the engine restarts.

## Push delivery

Pub/Sub push, SNS HTTPS subscriptions and Event Grid can post to a `webhook` trigger instead.

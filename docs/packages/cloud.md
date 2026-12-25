# AWS, Google Cloud and Azure

Package id: `fuse/pkg/aws`, `fuse/pkg/gcp`, `fuse/pkg/azure`

Object storage and messaging on the three main clouds, with their official Go SDKs. The
storage functions have the same inputs and outputs on every provider, so a workflow can move
between them by changing the function id and the credential.

| Provider | Storage | Messaging |
| --- | --- | --- |
| `fuse/pkg/aws` | `s3-get`, `s3-put`, `s3-list`, `s3-presign` | `sqs-send`, `sns-publish` |
| `fuse/pkg/gcp` | `storage-get`, `storage-put`, `storage-list`, `storage-signed-url` | `pubsub-publish` |
| `fuse/pkg/azure` | `blob-get`, `blob-put`, `blob-list`, `blob-sas-url` | `servicebus-send` |

To consume from queues and topics, use the [queue trigger](../triggers/queue.md).

## Credentials

Map keys from a credential (ADR-0031) on the edge, never as literals:

```json
{"source": "credential", "variable": "aws-prod.secretAccessKey", "mapTo": "secretAccessKey"}
```

| Provider | Inputs | Without them, when the server allows it |
| --- | --- | --- |
| aws | `region`, `accessKeyId`, `secretAccessKey`, `sessionToken`, `endpoint` | SDK default chain: IAM role, `AWS_*` variables, shared config |
| gcp | `serviceAccountJson` | Application Default Credentials (workload identity, metadata server) |
| azure | `connectionString`, or `accountName` + `accountKey`, or `accountUrl` / `namespace` | `DefaultAzureCredential` with `accountUrl` (blob) or `namespace` (Service Bus) |

A node without its own credentials fails by default. The server's own cloud identity (its IAM
role, Application Default Credentials or managed identity) belongs to the engine, and every
workflow author would share it. Set `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true` only on a server
where everyone who can save a schema may use that identity
([setup on AWS](../DEPLOYMENT.md#running-on-aws-with-a-role)). With it on, the schema still picks
`endpoint`, `accountUrl` and `namespace`, so the identity's credentials go to whatever host the
author names: AWS signs requests to a custom `endpoint` and sends the role's session token in
the `X-Amz-Security-Token` header, and Azure sends the managed identity's bearer token to the
account URL. GCP nodes need no key when
`STORAGE_EMULATOR_HOST` or `PUBSUB_EMULATOR_HOST` points them at an emulator.

`endpoint` with `forcePathStyle: true` points the S3 functions at any S3 compatible store
(MinIO, an [emulator](../SETUP.md#cloud-emulators), and Cloudflare R2, which also has [its own package](cloudflare.md)). `STORAGE_EMULATOR_HOST` and `PUBSUB_EMULATOR_HOST` work
for the GCP functions.

## Storage

The bucket input is `bucket` (`container` on Azure). `key` is the object key.

| Function | Inputs | Output |
| --- | --- | --- |
| get | `key`, `file` | `file` (object store key it was saved to) or `content` / `contentBase64` (up to 1 MiB), `contentType`, `size` |
| put | `key`, `file` or `content` or `contentBase64`, `contentType` | `key`, `size` |
| list | `prefix`, `limit` (default 1000) | `objects` (`key`, `size`, `updated`, `contentType`, `etag`), `count`, `truncated` |
| signed URL | `key`, `method` (`GET` or `PUT`), `expiresIn` (seconds, default 900, max 7 days) | `url`, `method`, `expiresAt` |

Files move through the engine object store (ADR-0019), so `s3-get` with `file` followed by
`sheet/csv-read` reads a CSV from S3 without the data passing through the node payloads.

Signed URLs: S3 signs with the access key; GCS needs a service account key (or the IAM
`signBlob` permission when running with Application Default Credentials); Azure needs the
account key (`connectionString` or `accountKey`).

## Messaging

All three take `body` (text is sent as is, anything else as JSON) and `attributes` (string map:
SQS message attributes, SNS message attributes, Pub/Sub attributes, Service Bus application
properties) and return `messageId`.

| Function | Target | Extra inputs |
| --- | --- | --- |
| `sqs-send` | `queueUrl` | `groupId`, `deduplicationId` (FIFO), `delaySeconds` |
| `sns-publish` | `topicArn` | `subject`, `groupId` (FIFO) |
| `pubsub-publish` | `topic` (id with `project`, or `projects/<p>/topics/<id>`) | `orderingKey` |
| `servicebus-send` | `queue` (queue or topic) | `sessionId`, `contentType` |

A step that runs again sends the same message with the same id, so that a queue can drop it: FIFO queues and topics of AWS
do it for 5 minutes, and Service Bus does it with duplicate detection turned on. Pub/Sub delivers it twice.
[What Fuse guarantees](../GUARANTEES.md)

## Limits

| Variable | Default | Meaning |
| --- | --- | --- |
| `CLOUD_MAX_OBJECT_BYTES` | `104857600` (100 MiB) | Largest object `get` reads or `put` writes. A read stops as soon as it passes the limit (or before, when the provider reports the size) |
| `CLOUD_TIMEOUT` | `2m` | Time limit for one call |
| `CLOUD_ALLOW_AMBIENT_CREDENTIALS` | `false` | See Credentials |

`get` without `file` returns the object inline, up to 1 MiB.

## AI agents

No aws, gcp or azure function is offered to `ai/agent` as a tool. Every one takes keys and an
endpoint or account URL as input, so a model would either need the keys in its context or, with
ambient credentials on, could send the server's identity to a host it picks. Use them as
workflow nodes, with values the schema author chose.

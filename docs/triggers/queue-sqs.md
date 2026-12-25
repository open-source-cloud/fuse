# Amazon SQS

Starts one workflow for each message on an SQS queue. The fields every queue trigger shares, the
trigger input and how delivery works are on the [queue triggers](queue.md) page.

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

| Field | Meaning |
| --- | --- |
| `queue` | The queue URL |
| `region` | AWS region (default from the environment) |
| `credential` | Credential with `accessKeyId`, `secretAccessKey` and, optionally, `sessionToken` |
| `endpoint` | Another endpoint, such as LocalStack. Needs `credential` |

## Without a credential

A trigger without `credential` is not started unless the server sets
`CLOUD_ALLOW_AMBIENT_CREDENTIALS=true`. Then the AWS SDK uses its normal chain: the IAM role of the
container or instance, and the `AWS_*` variables. Set it only on a server where everyone who can save
a schema may use that identity, because every trigger would share it. Even then, `queue` must be an
`https://...amazonaws.com` URL and `endpoint` stays empty, so the identity's token only goes to AWS.
See [ambient credentials](queue.md#ambient-credentials).

## Good to know

- SQS assigns the message id, and a message that comes again never starts a second run.
- `attributes` holds the SQS message attributes.
- Set the visibility timeout to 60 seconds or more: the engine holds a message for up to 30 seconds
  while the workflow is saved.
- Configure a redrive policy with `maxReceiveCount`, so a message that keeps failing stops coming back.
- An SNS HTTPS subscription can post to a [webhook trigger](../API.md#webhooks)
  instead, without signature checks.

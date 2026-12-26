# Google Cloud Pub/Sub

Starts one workflow for each message on a Pub/Sub subscription, either by pulling it or by having
Pub/Sub push it to a webhook. The fields every queue trigger shares, the trigger input and how
delivery works are on the [queue triggers](queue.md) page.

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "pubsub",
    "project": "acme-prod",
    "subscription": "orders-fuse",
    "credential": "gcp-orders"
  }
}
```

| Field | Meaning |
| --- | --- |
| `project` | GCP project id |
| `subscription` | Subscription id |
| `credential` | Credential with `serviceAccountJson` |
| `endpoint` | Another endpoint, such as the emulator. Needs `credential` |

## Without a credential

With `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true` on the server, a trigger without `credential` uses Google
Application Default Credentials, such as the service account of the container. A trigger may also run
without `credential` against the emulator the server sets with `PUBSUB_EMULATOR_HOST`. See
[ambient credentials](queue.md#ambient-credentials).

## Good to know

- Pub/Sub assigns the message id, and a message that comes again never starts a second run.
- `attributes` holds the Pub/Sub attributes. `deliveryCount` is set only when the subscription has a
  dead letter policy.
- The Pub/Sub client extends the ack deadline on its own.
- Configure a dead letter topic with max delivery attempts, so a message that keeps failing stops
  coming back.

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
- With `format` the workflow gets the [same input](queue.md#trigger-input) as from a queue trigger, and a
  message that comes again does not start a second run.
- Fuse answers 200 when the workflow is saved, within 5 seconds, and 503 otherwise. Pub/Sub then sends
  the message again.
- `verify` and `format` work alone too: `google` also covers Cloud Scheduler and Cloud Tasks.

SNS HTTPS subscriptions and Event Grid can post to a `webhook` trigger as well, without these checks.

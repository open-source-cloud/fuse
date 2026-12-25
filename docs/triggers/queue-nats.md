# NATS JetStream

Starts one workflow for each message on a NATS JetStream consumer. The fields every queue trigger
shares, the trigger input and how delivery works are on the [queue triggers](queue.md) page.

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "nats",
    "endpoint": "tls://nats-1.example.com:4222,tls://nats-2.example.com:4222",
    "queue": "ORDERS",
    "subscription": "fuse-orders",
    "credential": "nats-orders"
  }
}
```

| Field | Meaning |
| --- | --- |
| `endpoint` | `nats://host1:4222,nats://host2:4222`, or `tls://` (required) |
| `queue` | The stream |
| `subscription` | The durable pull consumer |
| `credential` | Credential with `username` and `password`, or `token`, or `creds` (the content of a `.creds` file) |

A user and password in the address are refused, because the schema would keep them. TLS checks the
certificate against the public authorities and the ones installed on the host.

## Good to know

- The stream and the durable pull consumer must exist, with explicit acks. Set the ack wait to 60
  seconds or more.
- The subject is in `attributes.nats_subject`, and the headers in `attributes`.
- Set max deliver on the consumer, so a message that keeps failing stops coming back.
- Core NATS without JetStream keeps no messages, so it is not supported.

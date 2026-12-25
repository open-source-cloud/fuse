# Kafka

Starts one workflow for each message on a Kafka topic. The fields every queue trigger shares, the
trigger input and how delivery works are on the [queue triggers](queue.md) page.

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "kafka",
    "endpoint": "tls://kafka-1.example.com:9093,kafka-2.example.com:9093",
    "queue": "orders",
    "subscription": "fuse-orders",
    "credential": "kafka-orders"
  }
}
```

| Field | Meaning |
| --- | --- |
| `endpoint` | `host1:9092,host2:9092`, with `tls://` in front to use TLS (required) |
| `queue` | The topic |
| `subscription` | The consumer group. Use one group per schema |
| `credential` | Credential with `username`, `password` and `mechanism` (`PLAIN` by default, `SCRAM-SHA-256` or `SCRAM-SHA-512`) |

A user and password in the address are refused, because the schema would keep them. TLS checks the
certificate against the public authorities and the ones installed on the host.

## Good to know

- Kafka keeps one position per partition, not an ack per message. Fuse takes up to `concurrency`
  messages, waits until each one has its workflow and commits.
- A message that cannot start its workflow is tried again in place, and holds back the ones behind it.
- A new group starts with the messages that arrive after the trigger, not with the ones the topic
  already holds. To read those, create the group at the beginning with the Kafka tools first.
- The key of a message is in `attributes.kafka_key`, and the headers in `attributes`. `deliveryCount`
  is always 0.

# RabbitMQ

Starts one workflow for each message on a RabbitMQ queue. The fields every queue trigger shares, the
trigger input and how delivery works are on the [queue triggers](queue.md) page.

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "rabbitmq",
    "endpoint": "amqps://rabbit.example.com:5671/orders",
    "queue": "orders",
    "credential": "rabbit-orders"
  }
}
```

| Field | Meaning |
| --- | --- |
| `endpoint` | `amqp://host:5672/vhost`, or `amqps://` for TLS (required) |
| `queue` | The queue. It must exist |
| `credential` | Credential with `username` and `password` |

A user and password in the address are refused, because the schema would keep them. TLS checks the
certificate against the public authorities and the ones installed on the host.

## Good to know

- A message that cannot start its workflow is tried again in place, and goes back to the queue when
  the engine stops.
- Set `messageId` when you publish: a message without one gets a new id on every delivery, so a lost
  ack can start a second run.
- The routing key is in `attributes.amqp_routing_key`, and the headers in `attributes`.
- `deliveryCount` is exact only on quorum queues.

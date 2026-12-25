# Azure Service Bus

Starts one workflow for each message on a Service Bus queue or topic subscription. The fields every
queue trigger shares, the trigger input and how delivery works are on the
[queue triggers](queue.md) page.

```json
"triggerConfig": {
  "type": "queue",
  "queue": {
    "driver": "servicebus",
    "queue": "orders",
    "credential": "azure-orders"
  }
}
```

| Field | Meaning |
| --- | --- |
| `queue` | The queue, or the topic when `subscription` is set |
| `subscription` | The topic subscription |
| `namespace` | `<name>.servicebus.windows.net`, used when there is no connection string |
| `credential` | Credential with `connectionString` |
| `endpoint` | Another endpoint, such as the emulator. Needs `credential` |

## Without a credential

With `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true` on the server, a trigger without `credential` uses
`DefaultAzureCredential` with `namespace`, such as the managed identity of the container. `namespace`
must then be a Service Bus domain (`*.servicebus.windows.net` and the sovereign clouds) and `endpoint`
stays empty. See [ambient credentials](queue.md#ambient-credentials).

## Good to know

- The sender sets `MessageId`. Two messages sent with the same `MessageId` start one run, and so do
  two identical bodies sent without one.
- `attributes` holds the application properties.
- Set the lock duration to 60 seconds or more: the engine holds a message for up to 30 seconds while
  the workflow is saved.
- Max delivery count (default 10) moves a message that keeps failing to the dead letter queue.
- Event Grid can post to a [webhook trigger](../API.md#webhooks)
  instead, without signature checks.

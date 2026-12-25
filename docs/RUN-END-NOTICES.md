# Run end notices

Fuse can tell another system each time a run ends, whatever its result, so that system does not have to
ask again and again. The notice is a signed webhook. To tell a person that something failed, use
[failure notices](FAILURE-NOTICES.md) instead.

There are two lists of destinations, and a run is told to both:

- `onEnd` in the workflow schema, for a system that follows one workflow.
- `RUN_END_NOTIFY` in the engine, for a system that follows every run, such as a console. A workflow
  cannot turn it off.

```json
{
  "id": "send-invoice",
  "onEnd": {
    "notify": [
      {
        "url": "https://billing.example.com/fuse",
        "secret": "{{secret:billing-hook}}",
        "headers": { "Authorization": "Bearer {{secret:billing-token}}" }
      }
    ]
  }
}
```

```bash
RUN_END_NOTIFY='[{"url":"https://console.example.com/fuse","secret":"{{secret:console-hook}}"}]'
```

| Field | Required | What it is |
| --- | --- | --- |
| `url` | yes | An `http` or `https` address |
| `secret` | yes | Signs the notice. Text, or `whsec_` and base64 |
| `headers` | no | Headers of your own. Those that start with `webhook-` are refused |

Each list has up to 10 destinations. The strings can hold `{{secret:NAME}}` and
`{{credential:ID.FIELD}}`, read when the notice is sent: in the environment of the run for `onEnd`, and in
`FUSE_ENVIRONMENT` for `RUN_END_NOTIFY`. The engine does not start if `RUN_END_NOTIFY` is not valid.

## The message

```json
{
  "type": "workflow.ended",
  "timestamp": "2026-12-25T12:00:00.123456Z",
  "data": {
    "workflowId": "01a2abaa-fcd4-735d-a4bc-91727e6020b7",
    "schemaId": "send-invoice",
    "workflowName": "Send invoice",
    "environment": "production",
    "status": "error",
    "nodeId": "charge",
    "error": "card refused",
    "metadata": { "client": "acme", "product": "billing" }
  }
}
```

- `status` is `finished`, `error` or `cancelled`. `nodeId` and `error` are only there with `error`, and
  `nodeId` only when one step is to blame.
- `metadata` is the [run metadata](API.md#run-metadata) of the run.
- The result is not in the message. Read it with `GET /v1/workflows/{workflowID}/result`.
- The error goes out as the step wrote it, up to 2,000 characters.

Answer `2xx` within 15 seconds: store the message and work on it later. Any other answer counts as a
failure, and redirects are not followed.

## Check the signature

Notices follow [Standard Webhooks](https://www.standardwebhooks.com), which has libraries for many
languages. Three headers come with each one:

| Header | Value |
| --- | --- |
| `webhook-id` | The same in every attempt of one notice |
| `webhook-timestamp` | When this attempt was made, in seconds since 1970 |
| `webhook-signature` | `v1,` and the base64 of HMAC-SHA256 over `id.timestamp.body` |

In Go:

```go
wh, err := standardwebhooks.NewWebhook(secret) // NewWebhookRaw([]byte(secret)) without whsec_
if err != nil {
    return err
}
if err := wh.Verify(body, r.Header); err != nil {
    w.WriteHeader(http.StatusUnauthorized)
    return nil
}
```

Check the signature over the body as it arrived, before you parse it.

## Delivery

- A notice is stored before the run shows as ended, so a crash does not lose it. After a restart, or on
  another replica, it is sent within about 5 minutes. On an engine that is idle it goes out with the next
  activity or restart.
- It is tried 5 times, after 30 seconds, 2 minutes, 10 minutes and 1 hour. Then it is given up. A
  receiver that was away for longer should list the runs it missed: `GET /v1/workflows?from=...`.
- It can arrive twice, when a replica stops between sending it and storing that it was sent. Skip a
  `webhook-id` you already have.
- Notices can arrive out of order. A failed run that is retried ends again and sends a new notice with a
  new `webhook-id` and a later `timestamp`.
- A sub-workflow is a run of its own and sends its own notice.
- With a [debounce](API.md#join-repeated-events), each joined event is a run that ends as `cancelled`, so a burst
  sends one notice for each event.
- When steps are [undone](UNDO.md), the notice goes out after the last one.
- A run started by a request with the header `X-Fuse-Failure-Notice` sends no notice. Every notice has this
  header, so one that starts a workflow through a webhook trigger cannot make a loop. A system that gets a
  notice and starts a run with `POST /v1/workflows/trigger` has to avoid the loop itself.

`GET /v1/workflows/{workflowID}` shows what was sent:

```json
{
  "workflowId": "01a2abaa-fcd4-735d-a4bc-91727e6020b7",
  "status": "finished",
  "endNotices": [
    {
      "id": "01a2abaa-fcd4-735d-a4bc-91727e6020b7-6",
      "result": "finished",
      "source": "engine",
      "status": "sent",
      "attempts": 1,
      "sentAt": "2026-12-25T12:00:00Z"
    }
  ]
}
```

The reasons are in [ADR-0099](adr/0099-run-end-notices.md).

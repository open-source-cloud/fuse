# Failure notices

Fuse can tell someone when a workflow fails: by e-mail, Telegram, WhatsApp or a webhook. The workflow
says who and how in `onFailure`. A server-wide default covers the workflows that say nothing. To tell
another system about every run, also those that work, see [run end notices](RUN-END-NOTICES.md).

```json
{
  "id": "daily-orders",
  "name": "Daily orders",
  "nodes": [],
  "edges": [],
  "onFailure": {
    "notify": [
      {
        "channel": "email",
        "input": {
          "driver": "resend",
          "apiKey": "{{secret:resend-key}}",
          "from": "fuse@example.com",
          "to": ["ops@example.com"]
        }
      },
      {
        "channel": "telegram",
        "input": { "token": "{{credential:ops-bot.token}}", "chatId": "-100123" }
      }
    ]
  }
}
```

A workflow can have up to 10 destinations. Each one is sent and tried again on its own.

## When a notice is sent

- Once per execution, when it ends in the state `error`: a step failed with no attempts left and no
  error edge, or the workflow reached its timeout.
- After the finished steps are [undone](UNDO.md), if they have an `undo`. The error then names the steps
  that could not be.
- Not on each automatic retry, not when an error edge handles the failure, and not when someone
  cancels the workflow, unless a step could not be undone.
- If you retry a node of a failed execution and it fails again, there is no second notice. A new
  execution gets its own.
- A sub-workflow is an execution of its own. If it fails and its parent fails with it, each one
  follows its own `onFailure` or the default.

With several replicas, one of them sends the notice. A notice that cannot be delivered is tried
3 times in total, after 30 seconds and then 2 minutes. If the engine stops in between, the notice is
sent after the restart or by another replica. If a replica dies while it is sending, the notice can
arrive twice.

## Channels

`input` takes the same inputs as the package function of the channel. Put tokens and passwords in
`{{secret:NAME}}` or `{{credential:ID.FIELD}}`: they are read when the notice is sent, in the
environment of the execution.

| `channel` | Same inputs as | Required | Filled in when missing |
| --- | --- | --- | --- |
| `email` | [`email/send`](packages/email.md) | `from`, `to`, and those of the driver | `subject`, `text` |
| `telegram` | [`telegram/send-message`](packages/telegram.md) | `token`, `chatId` | `text` |
| `whatsapp` | [`whatsapp/send-text`](packages/whatsapp.md), or `send-template` when `template` is set | `token`, `phoneNumberId`, `to` | `text`, or `variables` with the workflow name and the error |
| `webhook` | `url`, `headers`, `body` | `url` | `body` |

WhatsApp only delivers free text within 24 hours of the last message from that person, so use an
approved template with two body variables. A webhook is a `POST`. Any answer other than `2xx` counts as
a failure, and redirects are not followed. Its default body is:

```json
{
  "event": "workflow.failed",
  "workflowId": "01a2a9ac-d163-79af-9bcb-6fc94d8ec7e9",
  "schemaId": "daily-orders",
  "workflowName": "Daily orders",
  "environment": "production",
  "nodeId": "charge",
  "error": "card refused",
  "failedAt": "2026-12-24T20:10:05Z",
  "message": "Workflow failed: Daily orders\n\nError: card refused\n..."
}
```

## Your own text

Any string in `input` can use these fields:

| Field | Value |
| --- | --- |
| `{{failure.title}}` | `Workflow failed: ` and the workflow name |
| `{{failure.message}}` | The full default text, with a link to the trace when `PUBLIC_URL` is set |
| `{{failure.workflowName}}`, `{{failure.schemaId}}`, `{{failure.workflowId}}` | The workflow, its schema and the execution |
| `{{failure.nodeId}}` | The step that failed, empty on a workflow timeout |
| `{{failure.error}}` | The error, up to 2,000 characters |
| `{{failure.failedAt}}`, `{{failure.environment}}` | When and where |

This posts to a Slack or Google Chat webhook:

```json
{
  "channel": "webhook",
  "input": {
    "url": "{{secret:chat-webhook}}",
    "body": { "text": "{{failure.title}}: {{failure.error}}" }
  }
}
```

The error of the step goes out in the notice. Leave `{{failure.error}}` and `{{failure.message}}` out,
and set your own `text` or `body`, if errors can hold data the recipient must not see.

## Default for every workflow

`FAILURE_NOTIFY` holds the same list as `notify`, as JSON. The engine does not start if it is not valid.

```bash
FAILURE_NOTIFY='[{"channel":"webhook","input":{"url":"{{secret:chat-webhook}}"}}]'
```

Its references are read in `FUSE_ENVIRONMENT`. A workflow with its own `onFailure` does not use the
default, and `"onFailure": {"notify": []}` turns the notices off for that workflow.

## See what was sent

`GET /v1/workflows/{workflowID}` lists the notices of a failed execution, with `pending`, `sent` or
`failed`, the number of attempts and the last error:

```json
{
  "workflowId": "01a2a9ac-d163-79af-9bcb-6fc94d8ec7e9",
  "status": "error",
  "failureNotices": [
    { "channel": "email", "status": "sent", "attempts": 1, "sentAt": "2026-12-24T20:10:05Z" }
  ]
}
```

## No loops

A notice is not a workflow, so a notice that fails causes no other notice. A webhook notice can start
another Fuse workflow, for example to open a ticket. It carries the header `X-Fuse-Failure-Notice`, and
a workflow started by such a request sends no notice if it fails.

The reasons are in [ADR-0057](adr/0057-failure-notices.md).

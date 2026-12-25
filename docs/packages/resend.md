# Resend

Package id: `fuse/pkg/resend/...`

Sends e-mail through [Resend](https://resend.com) and creates what it needs there: templates, contacts, lists,
broadcasts, automations, inboxes, domains, webhooks and keys. It calls Resend's REST API
([ADR-0107](../adr/0107-resend-over-its-rest-api.md)).

To send a message and nothing more, the [email package](email.md) with `driver: resend` is enough.

| Package | Functions |
| --- | --- |
| `emails` | `send`, `send-batch`, `list`, `get`, `reschedule`, `cancel`, `share`, `list-attachments`, `get-attachment`, `metrics` |
| `received` | `list`, `get`, `list-attachments`, `get-attachment` |
| `templates` | `save`, `create`, `get`, `list`, `update`, `publish`, `duplicate`, `delete` |
| `contacts` | `save`, `create`, `get`, `list`, `update`, `delete`, `import`, `get-import`, `list-imports`, `add-to-segment`, `remove-from-segment`, `list-segments`, `set-topics`, `list-topics` |
| `contact-properties` | `create`, `get`, `list`, `update`, `delete` |
| `segments` | `create`, `get`, `list`, `update`, `delete`, `list-contacts` |
| `topics` | `create`, `get`, `list`, `update`, `delete` |
| `broadcasts` | `create`, `send`, `cancel`, `get`, `list`, `update`, `duplicate`, `delete`, `list-recipients`, `list-clicked-links` |
| `automations` | `create`, `get`, `list`, `update`, `stop`, `duplicate`, `delete`, `list-runs`, `get-run`, `cancel-run`, `retry-run` |
| `events` | `send`, `create`, `get`, `list`, `update`, `delete` |
| `suppressions` | `add`, `remove`, `get`, `list` |
| `inboxes` | `create`, `get`, `list`, `update`, `delete`, `list-threads`, `search-threads`, `list-emails`, `reply`, `forward`, `update-thread`, `create-label`, `list-labels`, `add-labels`, `create-draft`, `list-drafts`, `send-draft`, `delete-draft` |
| `domains` | `create`, `verify`, `get`, `list`, `update`, `connect-link`, `delete` |
| `webhooks` | `create`, `get`, `list`, `update`, `delete` |
| `api-keys` | `create`, `list`, `update`, `delete` |
| `api` | `usage`, and `request` for everything else |

`GET /v1/packages` lists every input and output.

## Credential

Every function takes `apiKey`. Map it from a credential on the edge, never as a literal:

```json
{"source": "credential", "variable": "resend.apiKey", "mapTo": "apiKey"}
```

A Resend key with "Sending access" can only send. Every other function needs "Full access".

## Sending

`emails/send` takes `to`, `from`, `subject`, and `html`, `text` or a `template`. Addresses can be
`ana@example.com` or `Ana <ana@example.com>`, as a list or separated by commas. `cc`, `bcc`, `replyTo`, `headers`,
`tags` (an object), `topicId` and `scheduledAt` (`in 1 hour` or an ISO 8601 date) are optional.

`attachments` is a list of object store keys, or of `{"file", "filename", "contentType", "contentId"}`. A `url` in place of
`file` makes Resend fetch it. With a `contentId` of `logo`, the HTML shows the picture as `<img src="cid:logo">`.

`emails/send-batch` sends any number of messages. What is set on the node applies to each one, and each item of
`emails` can change it:

```json
{
  "from": "Shop <news@example.com>",
  "template": "order-shipped",
  "emails": [
    {"to": "ana@example.com", "variables": {"ORDER": "1042"}},
    {"to": "bia@example.com", "variables": {"ORDER": "1043"}}
  ]
}
```

Fuse checks every message first, so a mistake in one sends none. Resend takes 100 at a time. If one of those
groups fails, the ones before it are already sent. A batch takes no attachments.

## Templates

`templates/save` creates the template, or changes the one with the same `alias`, and publishes it. A workflow
can run it many times. `draft: true` leaves the change unpublished, and mail keeps the old text.

```json
{
  "alias": "order-shipped",
  "name": "Order shipped",
  "subject": "Order {{{ORDER}}} is on its way",
  "html": "<p>Order {{{ORDER}}} left today.</p>",
  "variables": [{"key": "ORDER", "type": "string"}]
}
```

Send it with `template: order-shipped` and `variables`. `create` and `update` always make a draft: call
`publish` after them.

## Contacts and broadcasts

- `contacts/save` creates a contact or changes the one with the same address. It adds segments and topics and
  removes none.
- `contacts/import` takes a CSV file and works in the background. `get-import` says when it is done.
- `broadcasts/create` only writes a draft. `broadcasts/send` sends it to the segment, now or at
  `scheduledAt`. This way a person can approve it in between, with the [approval node](approval.md).

## Keys and signing secrets

Resend shows a new API key or a webhook's signing secret only once. `api-keys/create` and
`webhooks/create` save it in the credential `credentialId` (fields `apiKey` and `signingSecret`) and never
return it, because the output of a step is stored with the run. If it cannot be saved, the new key or webhook is
deleted and the node fails. In an existing credential with that id, the field gets the new value.

`api/request` refuses the calls that answer with a new secret, and takes signing secrets out of other answers.

## Start a workflow from Resend

Resend tells a webhook what happened: a delivery, a bounce, a complaint, a click, or mail that came in. Give the
trigger the type `svix`, which checks Resend's signature:

```json
"triggerConfig": {
  "type": "webhook",
  "webhook": {
    "path": "/resend",
    "secret": "{{credential:resend-hook.signingSecret}}",
    "verify": { "type": "svix" }
  }
}
```

Create it on Resend's side with `webhooks/create`: `endpoint` is `https://<engine>/v1/hooks/resend` for this path,
`events` is a list such as `["email.bounced", "email.received"]` and `credentialId` is `resend-hook`. Resend sends a
message again when it gets no answer. The same message starts only one run.

`email.received` has no body or files. Take `data.email_id` from it and call `received/get`. To save an
attachment, call `received/get-attachment` and give its `downloadUrl` to [`http/download`](http.md#download).

## When a step runs again

`emails/send`, `emails/send-batch`, `events/send`, and in `inboxes` `reply`, `forward`, `create-draft` and `send-draft` send
the key of the step. Resend then does the work once within 24 hours. Resend takes no key for the
others, so a `create` that is cut off in the middle can make a second one. The `save` functions find the first one.
[What Fuse guarantees](../GUARANTEES.md)

## Lists

`list` functions return `items`, `count`, `hasMore` and `next`. For the next page, pass `next` as `after`.

## Everything else

`api/request` calls any address of the [Resend API](https://resend.com/docs/api-reference/introduction):

```json
{"path": "/logs", "method": "GET", "query": {"limit": 10}}
```

The path cannot leave the API, so the key goes nowhere else.

## Limits

When Resend says that calls come too fast, the node waits as long as it asks and tries again, up to 5 times. A used up
daily or monthly quota fails at once. A failed call has Resend's error name and message.

## AI agents

No function here is offered to `ai/agent` as a tool, because each one takes the API key as input. Use them as
workflow nodes.

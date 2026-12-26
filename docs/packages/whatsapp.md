# WhatsApp

Package id: `fuse/pkg/whatsapp`

Sends WhatsApp messages through the official
[WhatsApp Business Platform Cloud API](https://developers.facebook.com/documentation/business-messaging/whatsapp/)
and connects a WhatsApp Business account with Meta's Embedded Signup, so nobody copies tokens by
hand. Inbound messages and status updates start workflows through the webhook trigger.

The Graph API version defaults to `v26.0`; set `apiVersion` on a node to pin another one.

## Connect an account (Embedded Signup)

1. Create a Meta app with the WhatsApp product and an Embedded Signup configuration. Save the
   app id and app secret as a credential, for example `meta-app` with fields `appId` and
   `appSecret`.
2. In your front end, run Embedded Signup (`FB.login` with your `config_id`). It returns a
   `code`, and the session event returns `waba_id` and `phone_number_id`.
3. Send them to a workflow (HTTP trigger) whose node runs `connect` with `code`, `appId`,
   `appSecret` (from the credential), and optionally `wabaId`, `phoneNumberId`, `pin` and
   `credentialId`.

`connect` exchanges the code for a business token, finds the account and number when they were
not given, subscribes your app to the account's webhooks, registers the number when a `pin` is
given, and saves a credential (default id `whatsapp`) in the workflow's environment with the
fields `token`, `wabaId`, `phoneNumberId` and `appSecret`. The token never appears in node output.

## Receive messages

Point your Meta app's webhook to `https://<engine>/v1/hooks/whatsapp/<name>` and give the trigger
Meta's verify token and the app secret, so both the `GET` handshake and every `POST` are checked:

```json
"triggerConfig": {
  "type": "webhook",
  "webhook": {
    "path": "/whatsapp/loja",
    "secret": "{{credential:whatsapp.appSecret}}",
    "challenge": { "verifyToken": "{{credential:meta-app.verifyToken}}" },
    "response": { "status": 200, "body": "EVENT_RECEIVED" }
  }
}
```

The default verification (`X-Hub-Signature-256`, HMAC-SHA256 of the body with the app secret)
is what Meta sends. The payload is the trigger input: messages are under
`trigger.entry[0].changes[0].value.messages`, status updates under `...value.statuses`.

## Functions

Send functions take `token` and `phoneNumberId` (map both from the credential), `to` (phone with
country code), optional `replyTo` (a wamid), `apiVersion` and `timeout`. They return `messageId` and
`waId`, the number as WhatsApp writes it in the `from` of the answers.
To have a workflow go on when the customer answers, see [Wait for an answer](../WAITING-FOR-ANSWERS.md#whatsapp).

| Function | What it sends | Main inputs |
| --- | --- | --- |
| `send-text` | Text | `text`, `previewUrl` |
| `send-template` | Approved template | `template`, `language` (required, exactly as approved, for example `pt_BR`), `variables` (body `{{1}}`, `{{2}}`...) or raw `components` |
| `send-media` | Image, document, audio, video or sticker | `type`, and `link`, `mediaId` or `file` (object store key, uploaded first), `caption`, `filename` |
| `send-interactive` | Reply buttons or a list | `body` with `buttons` (up to 3, `{id, title}`) or `button` + `sections`; `header`, `footer`; or a raw `interactive` object |
| `mark-read` | Read receipt | `messageId` |
| `download-media` | Saves inbound media to the object store | `mediaId`, `file` (key, default `whatsapp/<mediaId>/media.<ext>`) |
| `connect` | Embedded Signup, see above | `code`, `appId`, `appSecret`, ... |

Media URLs from Meta expire after a few minutes, so run `download-media` right after the
webhook arrives.

## The 24 hour window and rate limits

Outside 24 hours since the customer's last message, only templates are delivered. Meta answers
error `131047`; the node fails with `outsideWindow: true` so an error edge can fall back to
`send-template`.

Throughput and pair limits (`130429`, `131048`, `131056`) fail the node with `retryable: true`.
Use a retry policy with backoff (ADR-0022) and a rate limit on the node (ADR-0016).

## Limits and safety

- Files sent with `send-media` from the object store can be up to 100 MB (the Cloud API limit for
  documents; images, audio and video have lower limits that Meta enforces).
- `download-media` only sends the access token to Meta hosts (`*.fbsbx.com`, `*.facebook.com`,
  `*.whatsapp.net`). A media URL anywhere else fails the node.
- `apiVersion` must look like `v21.0`, and ids from input (`phoneNumberId`, `wabaId`, `mediaId`)
  may only hold letters, digits, `_` and `-`, so input cannot change which Graph API URL is
  called. Redirects are never followed.
- No whatsapp function is offered to `ai/agent` as a tool: each one takes the access token (or the
  app secret) as input, which a model would have to produce and its provider would see. Let an
  agent decide what to send and send it with a workflow node that maps the credential.
- Errors never include the query string of a request, so the OAuth `code`, app secret and app
  access token used by `connect` do not reach node output or logs.

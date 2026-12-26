# E-mail

Package id: `fuse/pkg/email`

Sends and reads e-mail. Sending works over SMTP or through Resend or Cloudflare Email Service.
Receiving works through the built-in SMTP receiver (an `email` trigger) or through a provider
that forwards inbound mail to a webhook, with `email/parse` turning the raw message into data.

For templates, contacts, broadcasts and the rest of Resend, see the [Resend packages](resend.md).

## Functions

| Function | What it does |
| --- | --- |
| `send` | Sends a message with the chosen driver |
| `parse` | Parses a raw RFC 5322 message into fields and saves its attachments |

### send

Common inputs: `from`, `to`, `cc`, `bcc`, `replyTo` (a string, a comma separated list or a list),
`subject`, `text` and/or `html`, `headers` (map), `attachments` and `timeout` (seconds, default
30). `driver` picks how the message leaves:

| Driver | Inputs |
| --- | --- |
| `smtp` (default) | `host`, `port` (587, or 465 with `tls`), `security` (`starttls`, `tls`, `none`), `username`, `password`. `none` with a `username` is refused unless `host` is `localhost` or a loopback address, so a password never crosses the network in clear text |
| `resend` | `apiKey` |
| `cloudflare` | `apiToken`, `accountId` (sends the raw MIME message) |

Pass secrets with credential mappings (`{"source":"credential","variable":"smtp.password","mapTo":"password"}`)
or `{{secret:NAME}}` refs, never as literals in the schema.

`attachments` is a list of object store keys (see [Files](sheet.md#files)) or of objects
`{"file": "...", "filename": "...", "contentType": "..."}`. Bcc recipients are never written to
the message headers.

A step that runs again, for example after a server stopped in the middle of it, sends the same key to Resend, which
then sends no second e-mail for 24 hours. SMTP and Cloudflare get the same `Message-ID`, and a second copy
can still arrive. [What Fuse guarantees](../GUARANTEES.md)

Output: `messageId`, `recipients` (count) and `provider` (the provider's id, for Resend and
Cloudflare).

### parse

Input: `file` (object store key), `raw` (the message as text) or `rawBase64`.

Output: `from`, `fromAddress`, `to`, `cc`, `replyTo`, `subject`, `date` (RFC 3339, UTC),
`messageId`, `inReplyTo`, `text`, `html` and `attachments`. Each attachment is saved to the
object store under `email/<hash>/<n>/<name>` (`n` is its position, so two attachments with the
same name do not overwrite each other) and listed with `file`, `filename`, `contentType` and
`size`, so the next node (for example `sheet/csv-read`) can read it by key. `file` is empty when the store does
not keep the attachment, such as an HTML file in a bucket that [refuses HTML](sheet.md#files). Legacy charsets such
as Latin-1 are decoded to UTF-8.

## Receiving mail

### Built-in SMTP receiver

Set `EMAIL_SMTP_ADDR` (for example `:2525`) and point an MX record, or a forwarding rule, at the
engine. Each schema with an `email` trigger claims an address or a whole domain:

```json
"triggerConfig": {
  "type": "email",
  "email": { "address": "pedidos@in.example.com", "environment": "production" }
}
```

`address` is a full address or a domain that starts with `@` (`@in.example.com`). The receiver
only accepts recipients that a schema claims and refuses the rest with `550`, so it is never an
open relay. Each accepted message starts the workflow once per schema; the trigger input is the
`parse` output plus `envelope` (`from` and `to`). A repeat of the same `Message-ID` within 24
hours is ignored before its attachments are saved, so sender retries neither start duplicate runs
nor store the files again. A message that is not valid MIME gets `554`, since sending it again will
not help. If the engine cannot start the workflow the sender gets `451` and tries again later.

A schema with `"type": "email"` but no `email.address` receives no mail; the engine logs a warning
once for it.

Routes are reloaded every 30 seconds, so a schema saved after startup starts receiving without a
restart.

| Variable | Default | Meaning |
| --- | --- | --- |
| `EMAIL_SMTP_ADDR` | empty (off) | Listen address |
| `EMAIL_SMTP_DOMAIN` | `localhost` | Name in the SMTP greeting |
| `EMAIL_SMTP_MAX_BYTES` | `26214400` | Largest message accepted |
| `EMAIL_SMTP_MAX_RECIPIENTS` | `50` | Recipients per message |
| `EMAIL_SMTP_TLS_CERT_FILE`, `EMAIL_SMTP_TLS_KEY_FILE` | empty | Enable STARTTLS |

The receiver does not check SPF, DKIM or DMARC. Put it behind a provider that does, or check the
sender in the workflow before acting on a message.

### Provider webhooks

Hosted platforms often cannot open port 25. In that case let a provider receive the mail and
call a `webhook` trigger:

- Cloudflare Email Routing: an Email Worker reads `message.raw` and posts it to the webhook as
  text; the first node is `email/parse` with `raw` mapped from the trigger input.
- Resend inbound: the webhook says only that a message came in. [`received/get`](resend.md#start-a-workflow-from-resend)
  fetches it, already parsed.

## AI agents

`send` is not offered to `ai/agent` as a tool: it takes the SMTP password or the provider API
key, and the host to send them to, as input. Send the agent's answer with a `send` node after
the agent node. `parse` is available as a tool.

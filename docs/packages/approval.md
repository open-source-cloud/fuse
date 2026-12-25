# Approval

Package id: `fuse/pkg/approval`

Asks people to approve something by e-mail or WhatsApp. The workflow waits for the answer, for up to
30 days, and goes on from there. It keeps waiting when the engine restarts.

## Before you start

Set `PUBLIC_URL` on the engine to its address on the internet, base path included. It must be `https`,
except on `localhost`. The people asked must be able to open `PUBLIC_URL/approvals/...` without a
password, so do not put basic auth in front of that path.

## Function: `request`

Each person gets a message with their own link. The link opens a page with the request, a comment
field and two buttons. The first answer decides, and the other links then only show what was decided.

| Input | Description |
| ----- | ----------- |
| `title` | Required. What needs approval, in one line of up to 200 characters |
| `message` | Details the person needs. Plain text, up to 10000 characters |
| `approvers` | Required. Up to 20 e-mails, phone numbers with country code, or objects such as `{"email": "ana@example.com", "name": "Ana"}` and `{"whatsapp": "5541999999999", "name": "Bia"}`. A list, or a string with commas |
| `expiresIn` | Time to answer, from `1m` to `720h`. Default `72h` |
| `onReject` | `fail` (default) or `continue`, see below |
| `language` | Language of the message and the page: `en` (default) or `pt-BR` |

To ask by e-mail, also set `emailFrom` and the account, with the same meaning as in
[`email/send`](email.md): `emailDriver`, `emailHost`, `emailPort`, `emailSecurity`, `emailUsername`,
`emailPassword`, `emailApiKey`, `emailApiToken`, `emailAccountId`.

To ask by WhatsApp, also set `whatsappToken` and `whatsappPhoneNumberId`, as in
[the WhatsApp package](whatsapp.md). WhatsApp only delivers free text to someone who wrote to your
number in the last 24 hours. For everyone else, set `whatsappTemplate` and `whatsappTemplateLanguage`
to an approved template that has:

- a body with one variable, `{{1}}`, which gets the title;
- a first button that opens a website, with the address `PUBLIC_URL/approvals/{{1}}`.

Map passwords and tokens from a credential.

| Output | Description |
| ------ | ----------- |
| `approved` | `true` only when a person approved |
| `decision` | `approved`, `rejected` or `expired` |
| `comment` | What the person wrote |
| `decidedBy` | E-mail or phone of the person whose link was used |
| `decidedAt` | When it was decided |
| `approvalId` | Id of the approval |

## Choosing the path

With `onReject: "fail"`, a rejection or an expired request fails the node. The workflow follows the
`onError` edge, or stops with an error when there is none. Nothing after the node runs by accident.

With `onReject: "continue"`, the node always succeeds and its edges choose by `approved`:

```json
{ "id": "yes", "from": "ask", "to": "pay", "conditional": { "name": "approved", "value": true } },
{ "id": "no", "from": "ask", "to": "tell-requester", "conditional": { "name": "approved", "value": false } }
```

An edge without a condition is followed whatever the answer is. A full example is in
[`examples/workflows/approval-example.json`](../../examples/workflows/approval-example.json).

## Security

- The link is a credential: whoever has it can answer as that person. The message says so. Send it
  only to addresses you trust, and be careful when `approvers` comes from outside data.
- Tokens have 256 random bits. The engine stores only their SHA-256 hash, and never logs or returns
  them. A link stops working after the answer, after the deadline and when the workflow ends.
- Opening a link never approves. Mail scanners and chat previews open links by themselves.
- An API key cannot answer an approval: the async result endpoint refuses that step. A key with write
  access can still change the workflow itself.
- AI agents cannot use this package as a tool.

## Limits

- If at least one person is reached, the node waits. Who was not reached, and why, is in
  [`GET /v1/workflows/{workflowID}/approvals`](../API.md#approvals). If nobody is reached, the node fails.
- A retry policy on the node helps when sending fails. It does not ask again after a rejection.
  Retrying the failed node by hand does ask again, with new links.
- Inside a `system/foreach`, a restart starts the loop again and asks again. Answers on the first
  links are then ignored.

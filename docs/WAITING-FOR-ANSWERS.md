# Wait for an answer

A workflow asks a customer something and goes on when they answer, minutes or days later. The answer
starts a workflow of its own, for example the one of your WhatsApp webhook. That workflow does not know which
execution asked. It knows a phone number or an order, and that is the **key**.

- `system/wait` puts the execution to sleep until an answer comes for its `key`.
- `system/resume`, in any other workflow, gives the answer to who waits for that key.

While it waits, an execution uses no worker and survives restarts. With several replicas, the answer may arrive on any of them.

## Ask and wait

[`ask-and-wait-example.json`](../examples/workflows/ask-and-wait-example.json) waits up to 24 hours for a
"yes" or a "no" of one phone number:

```json
{ "id": "wait-for-the-customer", "from": "start", "to": "answer", "input": [
  { "source": "flow", "variable": "start.phone", "mapTo": "key" },
  { "source": "schema", "value": "lower(data.text) in [\"yes\", \"no\"]", "mapTo": "filter" },
  { "source": "schema", "value": "24h", "mapTo": "timeout" }
] }
```

| Input | Meaning |
| --- | --- |
| `key` | What the answer is found by, up to 255 characters. A number and the same number as text are one key |
| `filter` | An [expression](https://expr-lang.org/docs/language-definition) over `data`, the answer. Only an answer for which it is true ends the wait. For any other, the execution goes on waiting |
| `timeout` | How long to wait, such as `30m` or `72h`. Empty waits without end |

All three are optional. Without a key, the answer needs the [ID of the wait](API.md#awakeables-systemwait).

The output is `data`, the answer. Map it whole, as `answer.data`, and take what you need from it in the next step. When the time is over the step fails, and an edge with `"onError": true` says what
to do then, such as to ask again.

## Give the answer

[`message-received-example.json`](../examples/workflows/message-received-example.json) gets a message and hands
it to the workflow that waits for the sender. When nobody waits, it begins a conversation:

```json
{ "id": "nobody-waited", "from": "deliver", "to": "new-conversation",
  "conditional": { "name": "nobody", "value": false } }
```

| Input | Meaning |
| --- | --- |
| `key` | The key that the other workflow waits for |
| `data` | The answer. A value that is not an object comes out of the wait as `data.value` |
| `all` | Give it to everyone who waits for the key. Otherwise only the execution that began to wait last gets it |
| `required` | Fail when nobody waits, so that the [retry](adr/0022-retry-and-error-handling-model.md) of the node tries again |

It outputs `resumed`, `count` and `workflowIds`, and its edges choose by `resumed`: `true` or `false`.

From outside a workflow, call [`POST /v1/awakeables/resolve`](API.md#awakeables-systemwait), or `ResolveByKey` in the Go client.

## Choose the key

- Anyone who can start the workflow that answers can answer for any key it takes. Take the key from what the
  channel proves, such as the sender of a signed webhook, and not from what a person typed.
- Put a prefix when two kinds of things could be equal: `order:123` and `invoice:123`. The two workflows must build
  the same text.
- A key counts inside one environment. A wait in `staging` never gets an answer from `production`.
- Keys and filters are stored as they are and shown by the API. Do not put a secret in them.

### WhatsApp

WhatsApp does not always write a number as you do: some numbers in Brazil lose the 9 after the area code. The
[send functions](packages/whatsapp.md#functions) return `waId`, the number as it comes in the `from` of the answers.
Wait for that one.

The workflow of the webhook gets messages and also status updates, which have no sender. So it looks first:

```json
{
  "nodes": [
    {"id": "trigger", "function": "fuse/pkg/debug/nil"},
    {"id": "is-message", "function": "fuse/pkg/logic/if"},
    {"id": "answer", "function": "system/resume"},
    {"id": "new-conversation", "function": "fuse/pkg/data/transform"}
  ],
  "edges": [
    {"id": "read", "from": "trigger", "to": "is-message", "input": [
      {"source": "flow", "variable": "trigger.entry[0].changes[0].value.messages[0].from", "mapTo": "phone"},
      {"source": "schema", "value": "phone != nil", "mapTo": "expression"}
    ]},
    {"id": "deliver", "from": "is-message", "to": "answer", "conditional": {"name": "true", "value": true}, "input": [
      {"source": "flow", "variable": "trigger.entry[0].changes[0].value.messages[0].from", "mapTo": "key"},
      {"source": "flow", "variable": "trigger.entry[0].changes[0].value.messages[0]", "mapTo": "data"}
    ]},
    {"id": "nobody-waits", "from": "answer", "to": "new-conversation", "conditional": {"name": "nobody", "value": false}, "input": [
      {"source": "flow", "variable": "trigger.entry[0].changes[0].value.messages[0]", "mapTo": "data"},
      {"source": "schema", "value": "data.text.body", "mapTo": "expression"}
    ]}
  ]
}
```

The text of a message is in `data.text.body`, so a filter on it is `lower(data.text.body) in ["yes", "no"]`.

### E-mail

An answer names the message it answers. When you send with [SMTP](packages/email.md), wait for the `messageId` of the
`send` node, and answer with the `inReplyTo` of the received message. Resend and Cloudflare return an ID of their own, which does
not come back, and some SMTP services, such as Amazon SES, replace the one that was sent. There, wait for the address of the person and answer with `fromAddress`.

The sender of an e-mail can be forged. [Check it](packages/email.md#receiving-mail) before an answer that matters.

## When the answer comes too soon

Between the question and the wait there is a moment in which nobody waits yet. A person rarely answers that fast, but a
system does. Set `required` and a retry, and the step tries again until the wait is there:

```json
{ "id": "deliver", "function": "system/resume",
  "retry": { "maxAttempts": 5, "backoff": { "type": "fixed", "initialInterval": "1s" } } }
```

An answer that nobody waited for is not kept.

## What is certain

- One answer ends a wait. Of two that arrive together, one gets `resumed: true` and the other goes on to the
  next execution that waits, or to `nobody`.
- A `system/resume` that runs again after a crash gives its answer to the same executions, and to no other.
- `POST /v1/awakeables/resolve` does the same for requests with the same `idempotencyKey`.
- An execution that ends or is cancelled waits for nothing anymore.

Why it works this way is in [ADR-0109](adr/0109-wait-for-an-answer-by-key.md).

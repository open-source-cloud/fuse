# Workflows as APIs

A workflow can say what it takes and what it gives back, and a caller can wait for its result. With a
webhook, that makes it an HTTP API: checked JSON goes in and checked JSON comes out. The design is in
[ADR-0082](adr/0082-typed-workflows-and-synchronous-results.md), and a complete example is
[`order-quote-api-example.json`](../examples/workflows/order-quote-api-example.json).

Everything here is optional. A schema that uses none of it works as before.

## Typed input and output

```json
"input": {
  "schema": {
    "type": "object",
    "required": ["customer", "quantity"],
    "properties": {
      "customer": { "type": "string" },
      "quantity": { "type": "integer", "minimum": 1 },
      "discount": { "type": "number" },
      "tier": { "type": "string", "enum": ["basic", "gold"] },
      "note": { "type": ["string", "null"] }
    }
  }
},
"output": { "model": "quote@2", "value": "quote.result" }
```

| Field | Meaning |
| --- | --- |
| `schema` | A [JSON Schema](https://json-schema.org), written in place |
| `model` | A saved [data model](DATA-MODELS.md) instead: `order` (its latest version) or `order@2` |
| `strict` | Refuse fields that the schema does not list, at every level. On unless set to `false` |
| `value` | Only in `output`: where the result is, as `node` or `node.field` |

- **Types** are `string`, `integer` (a whole number), `number` (with decimals), `boolean`, `object`,
  `array` and `null`, with `enum`, `required` and nesting. Nothing is converted: `"10"` is not a
  number, with `strict` or without.
- **Strict** closes each object that lists its `properties`. An object without any, or one that has its
  own `additionalProperties`, stays as it is written.
- **The input** is checked before the first step, whatever starts the workflow. The HTTP API and a
  webhook answer `400` and start nothing. With any other trigger the execution ends in error, and says why.
- **The result** is `output.value`. Without it, it is the `body` of a `system/respond` node, or the
  output of the node with nothing after it. When several nodes have nothing after them, it is an
  object with each output under the id of its node.
- A result that does not fit the output ends the execution in error, so a caller never gets it.

A refusal names every problem, up to 50:

```json
{
  "message": "the request does not fit what the workflow accepts: items.0.quantity: must be an integer, got the text \"10\"; extra: is not a known field",
  "code": "INVALID_INPUT",
  "fields": ["items.0.quantity", "extra"],
  "problems": [
    { "field": "items.0.quantity", "message": "must be an integer, got the text \"10\"" },
    { "field": "extra", "message": "is not a known field" }
  ]
}
```

A schema that cannot be used, or a data model that does not exist, is refused when the workflow is saved.

## Wait for the result

Add `wait` to a trigger:

```bash
curl -X POST http://localhost:9090/v1/workflows/trigger -H "Content-Type: application/json" \
  -d '{"schemaID":"quote","input":{"customer":"c1","quantity":2},"wait":"10s"}'
```

- **It ended in time:** `200` with `status`, and the `output` of a workflow that finished or the `error`
  of one that failed.
- **It did not:** `202` with its `status`, `workflowId` and `resultUrl`, also in the `Location` header.
  The workflow goes on.

A workflow that waits for a person, an event or a sleep longer than the wait is answered with `202` at
once, because waiting would not help.

**`GET /v1/workflows/{workflowID}/result`** gives the same answer later, and also takes `?wait=10s`. It
answers `202` while there is no result. An execution can be read until it is deleted by
[retention](DEPLOYMENT.md).

`SYNC_MAX_WAIT` (default `15s`) caps every wait. Keep it under the time after which a proxy in front
cuts requests. Any replica can wait for a workflow that another one runs; it then reads the database up
to once a second.

## A webhook as an API

```json
"triggerConfig": {
  "type": "webhook",
  "webhook": {
    "path": "/order-quotes",
    "method": "POST",
    "auth": { "type": "bearer", "token": "{{secret:quotes-token}}" },
    "request": {
      "headers": { "names": ["X-Request-Id"] },
      "query": { "schema": { "type": "object", "properties": { "currency": { "enum": ["USD", "BRL"], "type": "string" } } } }
    },
    "reply": { "wait": "10s", "status": 200, "headers": { "Cache-Control": "no-store" } }
  }
}
```

A webhook with `auth`, `request` or `reply`, or whose workflow has an `input`, is an API:

- It only answers its `method` (`POST` by default; also `GET`, `PUT`, `PATCH`, `DELETE`). Others get `405`.
  Two workflows can share a path with different methods.
- The body is at most 1 MiB, or `request.maxBodyBytes` up to 10 MiB. A larger one gets `413`.
- With `request` or an `input`, the body must be JSON sent as `application/json`. Files, forms and binary
  bodies get `415`. A file in base64 is text like any other, so it is only held back by the size limit and by
  a `maxLength` in the schema.

Webhooks that use none of these keep accepting anything, as before.

### Who can call it

| `auth.type` | The caller sends |
| --- | --- |
| `none` | Nothing. Anyone can call it |
| `apiKey` | `Authorization: Bearer <key>`, with a Fuse API key that has the `write` scope |
| `bearer` | `Authorization: Bearer <token>`, where `token` is a `{{secret:NAME}}` or `{{credential:ID.FIELD}}` reference |
| `signature` | The signature that `secret` and `verify` describe ([webhooks](API.md#webhooks)) |

A refused call gets `401`, or `403` for a key without the scope. Without `auth` a webhook is open, or
signed when it has a `secret`, as before. A signature covers the body, and not the query or the headers.
A webhook that verifies a Google token has the type `signature` and no `secret`. One with the format
`pubsub` can have a typed input, but no `request` or `reply`: the sender only wants to know that the
message was saved.

### Headers and query

With `request`, the trigger input also has `httpRequest`, with `method`, `path`, `query` and `headers`:

```json
{ "source": "flow", "variable": "trigger.httpRequest.query.currency", "mapTo": "currency" }
```

- Only the headers in `names` are passed on, under lower case names. A schema can describe them too.
- `query` and `headers` arrive as text, so each value is read as the type its schema declares: `?page=2`
  is a number when `page` is an `integer`. Without a schema all of them are text.
- The trigger input is stored with the execution. So a header whose name looks like a credential
  (`Authorization`, `Cookie`, `X-Api-Key` and others with words such as `token` or `secret`) is refused
  when the workflow is saved, and a query parameter with such a name is left out. That includes names
  such as `pageToken`: call it `cursor` instead.

### The reply

With `reply`, the caller gets the result as JSON with `reply.status`. For more control, end the workflow,
or any branch of it, with a `system/respond` node:

| Input | Meaning |
| --- | --- |
| `status` | HTTP status, from 200 to 599 (default 200) |
| `headers` | Headers of the reply |
| `body` | Sent as JSON. Text goes as it is when `headers` has another `Content-Type` |

The reply is sent when the node runs, and the workflow goes on: answer first, do the slow part after. When
several run, the first in the order of `nodes` is the one used. A body with a status under 400 must fit the `output`.

| What happened | The caller gets |
| --- | --- |
| The workflow finished | The result, with `reply.status` |
| A `system/respond` node ran | Its status, headers and body |
| It is still running or waits for someone | `202` with `workflowId` and `resultUrl` |
| It failed | `500` with the code `WORKFLOW_FAILED` and the `workflowId`. The reason is only in the trace |

`resultUrl` needs an API key when the engine asks for keys. It is a full address when `PUBLIC_URL` is set.

## Limits

- The path of a webhook has no parameters, such as `/orders/{id}`. Use the query or the body.
- Whole numbers above 2^53 lose precision, as in any JSON number the engine reads. Send them as text.
- With [A2A](API.md#publish-a-workflow-as-an-agent-a2a), `input` describes what the engine receives, which is the message
  (`message`, `data`, `messageId`, `contextId`), and the result is `a2a.output`, or `output.value` without it.
- A sub-workflow that is refused, fails or is cancelled fails the step of its parent, as with any other step:
  the step is tried again if it has `retry`, each time with a new sub-workflow, then the `onError` edge is followed,
  and without one the parent ends in error. The step still has `workflowId`, `status` and `output`, and now `error`.
  A step with `async` does not wait, so it does not fail.

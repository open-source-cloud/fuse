# AI data nodes

The `fuse/pkg/ai` package has four nodes for data work. The first three are built on structured output
([ADR-0030](adr/0030-structured-output-enforcement.md)), the last on decision models
([ADR-0048](adr/0048-decision-models.md)):

| Node | What it does |
| --- | --- |
| `ai/extract` | Pulls typed fields out of free text (emails, documents, chat messages) and images. |
| `ai/transform` | Maps a record (object, list or text) to a target schema: rename, convert, normalize. |
| `ai/classify` | Picks one of your labels for a text, with a confidence. |
| `ai/decide` | Answers yes/no, choice and score questions with probabilities. |

All return `{ "output": {...}, "model": "...", "usage": {...} }`, where `model` is the one that
answered.

## Extract and transform

`output` always matches the field list: required
fields are present with the right type, and optional fields the model could not fill are left out
rather than guessed. If the model answers with a missing or wrongly typed field, the node asks once
more with the reason; if that also fails, the node fails with the error and the tokens spent.

### Inputs

| Input | Node | Notes |
| --- | --- | --- |
| `input` | both | Text for `ai/extract`; any record for `ai/transform` (objects are sent as JSON). |
| `images` | `ai/extract` | Object store keys of images to read, instead of `input` or with it. See [Images](#images). |
| `fields` | `ai/extract` | List of `{name, type, description, required}`. |
| `schema` | `ai/extract` | A JSON Schema object, instead of `fields`. |
| `outputSchema` | `ai/transform` | Same shape as `fields`. |
| `instructions` | both | Extra rules added to the system prompt, for example "amounts are in USD". |
| `provider`, `model` | both | Default to `LLM_DEFAULT_PROVIDER` and the provider's model. |
| `fallbackModels` | both | Models to try next, see [below](#fallback-models). |
| `temperature` | both | Defaults to `0`, so the same input gives the same output. |

Field types: `string`, `int`, `float`, `bool`, `array`, `map`, `any` (default `string`). Write a
`description` for any field whose meaning is not obvious: it is sent to the model. Fields can say more
about their values, and the node checks every answer against it:

| Key | Use |
| --- | --- |
| `fields` | The fields of an `object`, or of each object of an `array`. Up to 5 levels and 200 fields. |
| `items` | The type of each value of an `array` without `fields`. |
| `enum` | The values a `string` may have. |
| `format` | `date` (`2026-01-31`), `date-time` (RFC 3339) or `decimal`. |

Use `decimal` for amounts of money. The value stays text, such as `"1234.50"`, so no digit is lost.

```json
[
  { "name": "currency", "enum": ["BRL", "USD"], "required": true },
  { "name": "issuedOn", "format": "date" },
  { "name": "items", "type": "array", "required": true, "fields": [
    { "name": "description", "required": true },
    { "name": "price", "format": "decimal", "required": true }
  ] }
]
```

When you already have a JSON Schema, give it to `ai/extract` in `schema` instead of `fields`. The root
must be an object. The model gets the schema as written, and its answer is checked against it. `$ref`
works inside the document (`#/$defs/...`); remote references are refused. Give every list its `items`,
because some providers reject a list without it.

The `outputSchema` of `ai/chat` and `ai/agent` takes the same shape.

### Images

`images` takes up to 10 object store keys, with 20 MB together: PNG, JPEG, WebP or GIF. The model sees the
images before the text of `input`, which may be empty. Choose a model that reads images: one that does not
fails with the message of its provider.

```json
{
  "images": ["uploads/receipt.jpg"],
  "fields": [
    { "name": "store", "required": true },
    { "name": "total", "format": "decimal", "required": true }
  ]
}
```

### Fallback models

`fallbackModels` lists up to 5 models to try, in order, when the first one fails or still gives an
answer that does not fit the fields. An entry is a model id of the same provider, or
`{ "provider": "gemini", "model": "gemini-2.5-flash" }`. `ai/classify` accepts it too. `usage` adds up
the tokens of every model that was tried.

## Classify

`classes` is a list of labels, or of `{label, description}` when a label needs explaining. `output` is
`{label, confidence, accepted}`.

- `minConfidence` sets the confidence below which `accepted` is false. With `fallbackLabel`, for example
  `review`, such a text gets that label and the model's own goes to `suggestedLabel`.
- With a chat model, `confidence` is what the model says about itself, so treat it as a hint.
- With `decisionModels`, for example `["typesafe/jev-1.16"]`, `confidence` is the probability the model
  gave the label, and `probabilities` has every label.

An edge can follow a label: `"conditional": { "name": "complaint", "value": "complaint" }`.

## Decide

`ai/decide` asks a decision model, such as Jev, about `input` (text, an object or a list). These models
do not write text: they return how likely each answer is. Only the `openrouter` provider serves them, so
it needs `LLM_OPENROUTER_ENABLED=true` and a key.

```json
[
  { "name": "refund", "question": "Is the customer asking for a refund?", "minProbability": 0.8 },
  { "name": "team", "type": "choice", "question": "Which team should answer?",
    "options": { "shipping": "Late, lost or damaged packages", "billing": "Charges and invoices" } },
  { "name": "anger", "type": "score", "question": "How upset is the customer?",
    "options": ["calm", "annoyed", "furious"] }
]
```

`output` has one entry per question: `{decided, answer, probability}`. `answer` is `true` or `false`, a
label, or a position on the scale starting at 0. `decided` is false, and `answer` is absent, when the
model refused or was less sure than `minProbability`. Send those cases to a person. An edge can branch on
an answer:

```json
"conditional": { "name": "refund", "type": "expression", "expression": "output.output.refund.answer == true" }
```

`models` sets which models to try, in order; the default is `typesafe/jev-1.16`, then
`google/gemini-decision-2`. Probabilities of different models are not comparable, so measure
`minProbability` on your own data for the model you use.

The request only goes to backends that neither keep it nor train on it. Set `zeroDataRetention` to false
to allow others. See [ai-decide-example.json](../examples/workflows/ai-decide-example.json).

## Test a change

To score a new prompt or model on saved examples before you use it, see [test sets](AI-TESTS.md).

## Batches with foreach

Put the node right after a `system/foreach` node and map the current item on the `each` edge:

```json
{
  "from": "emails",
  "to": "extract-invoice",
  "conditional": { "name": "each", "value": "each" },
  "input": [
    { "source": "flow", "variable": "emails.item", "mapTo": "input" },
    { "source": "schema", "value": [{ "name": "total", "type": "float", "required": true }], "mapTo": "fields" }
  ]
}
```

`concurrency` on the foreach node sets how many items run at once. The `done` edge gets `results`,
one `{output, usage}` per item, in item order, so token usage is reported per item and also recorded
in the LLM metrics ([ADR-0029](adr/0029-llm-cost-and-usage-tracking-and-budgets.md)). See
[ai-extract-batch-example.json](../examples/workflows/ai-extract-batch-example.json) and
[ai-transform-example.json](../examples/workflows/ai-transform-example.json).

## One LLM key per customer

Provider keys can come from a credential instead of the process environment
([ADR-0031](adr/0031-settings-secrets-and-environments.md)), and credentials have one value per
environment. To bill each customer on their own key:

1. Create an environment per customer (`PUT /v1/environments/customer-a`).
2. Store the customer's key in a credential for that environment:
   `PUT /v1/credentials/openai?environment=customer-a` with
   `{"type": "openai", "fields": {"apiKey": "sk-..."}}`.
3. Point the provider at the credential: `LLM_OPENAI_ENABLED=true`, `LLM_OPENAI_CREDENTIAL=openai`
   (and no `LLM_OPENAI_API_KEY`).
4. Trigger with the customer's environment: `{"schemaID": "...", "environment": "customer-a"}`.

Every AI node in that run, including each foreach item, then uses that customer's key.

## JSON output of the provider

`ai/extract`, `ai/transform`, `ai/classify`, and `ai/chat` and `ai/agent` with an output schema, get the
object by forcing the model to call a tool. That works on every provider. `LLM_<PROVIDER>_JSON_SCHEMA_OUTPUT=true`
sends the schema as the provider's own JSON output instead. The answer is checked the same way, and asked for once more
when it does not fit.

Turn it on for models that support a JSON schema as the response format, for example a small local
model that is bad at tool calls. A model without it fails with the provider's error. Before you use it with OpenAI, OpenRouter or
Ollama, know that the schema is sent in strict mode, where every field is required: a field you marked as
optional comes back with some value, which can be a made-up one, instead of being left out.

## Prompt caching

OpenAI and Gemini cache long prompts on their own. Anthropic does it when asked:
`LLM_ANTHROPIC_PROMPT_CACHE=5m` (or `1h`) keeps the tools, the system prompt and the conversation for that long
after each use. It pays off for agents with many turns, and for nodes that run often with the same long
system prompt. Anthropic charges more to write the cache and much less to read it, so a prompt that is
sent once costs more with it. `usage.cachedTokens` in the node's output is the part of `promptTokens` that
was read from the cache.

## Spending limits

No limit is set by default. Amounts are in US dollars, and days and months are in UTC.

The operator sets limits for the whole engine:

| Variable | Caps |
| --- | --- |
| `LLM_SPEND_LIMIT_RUN_USD` | Each run of every workflow |
| `LLM_SPEND_LIMIT_DAY_USD` | All workflows together, per day |
| `LLM_SPEND_LIMIT_MONTH_USD` | All workflows together, per calendar month |

An author sets limits for one workflow, next to `nodes` and `edges` in the schema:

```json
"spendLimit": { "runUsd": 0.5, "dayUsd": 5, "monthUsd": 50 }
```

Every limit that is set applies, so a workflow cannot raise the engine's.

When a limit is used up, the next model call is not made and the node fails with
`AI spending limit reached`, the scope and the amounts. A call that already started runs to its end. The
total can therefore pass the limit by the cost of the calls in progress: one call in a sequence, or up to
one per item running at once in a `foreach`. Leave room for that.

The cost of a call comes from:

1. OpenRouter, which reports it. No setup is needed, also for `ai/decide`.
2. `LLM_PRICES` for the other providers: `provider/model=prompt:completion`, in US dollars per million
   tokens, separated by commas. `provider/*` covers the other models of a provider.
   Example: `LLM_PRICES=openai/gpt-4o=2.50:10,gemini/*=1:5`. Copy the prices from your provider and
   update them when they change.
3. Ollama is free unless `LLM_PRICES` has a price for it.

While a limit applies, a model with no known price is refused before the call, and the error says what to
add to `LLM_PRICES`. A free model keeps working after the limit, so it can be the last of
`fallbackModels`.

Tokens read from or written to a prompt cache count at the prompt price. Reads cost less than that. Writes
to Anthropic's cache cost more, about 1.25 times for `5m` and 2 times for `1h`, so with
`LLM_ANTHROPIC_PROMPT_CACHE` the bill can be above the count. Raise the prompt price in `LLM_PRICES` to stay on the safe side.

The count is kept in the database, for all replicas. With the memory driver it is lost at a restart. It goes
on without a limit too, so a limit set in the middle of a month starts from what was already spent. A call
that times out may be billed by the provider without
being counted, so also set a limit in the provider's own account. See
[ADR-0058](adr/0058-ai-spending-limits.md).

## See what was spent

What each model call cost is recorded, with or without a limit. `GET /v1/ai/spend` adds it up:

```http
GET /v1/ai/spend?from=2026-12-01&to=2026-12-31&groupBy=meta.client
```

```json
{
  "from": "2026-12-01",
  "to": "2026-12-31",
  "groupBy": "meta.client",
  "total": { "costUsd": 12.4, "unpricedCalls": 0 },
  "items": [
    { "key": "acme", "costUsd": 9.1, "unpricedCalls": 0 },
    { "key": "zeta", "costUsd": 2.8, "unpricedCalls": 0 }
  ],
  "more": false
}
```

| Parameter | What it does |
| --- | --- |
| `from`, `to` | First and last day, in UTC, up to 366 days. Default: this month until today |
| `groupBy` | `schema` (default), `day`, or `meta.NAME` for a value of the [run metadata](API.md#run-metadata) |
| `schemaId` | Only runs of this workflow |
| `meta.NAME` | Only runs with this value, for example `groupBy=day&meta.client=acme`. One at most, and not together with `groupBy=meta.NAME` |
| `limit` | Most items, up to 1,000 (default 100). `more` tells that there are others |

- `total` has every run that the filters let through. By a value of the metadata it can be more than the sum
  of the items: the rest was spent by runs without that value.
- `unpricedCalls` counts the calls whose cost is unknown, because the provider did not report it and
  `LLM_PRICES` has no price for the model. They are not in `costUsd`. While it is above zero, the real cost is
  higher. A price added later does not change calls already made.
- Free models are not recorded. Calls made without a limit before this feature existed are missing.
- A sub-workflow is a run of its own. To count it for a client, give its schema the same `runMetadata` and
  pass the value in its input.
- The daily totals stay after the retention deletes the runs, with the values of the metadata. Do not use a
  value that is different in every run, such as an order number: each one is a row that stays.

`GET /v1/workflows/{workflowID}` has `aiSpend` with the cost of one run. The reasons are in
[ADR-0100](adr/0100-ai-spend-report.md).

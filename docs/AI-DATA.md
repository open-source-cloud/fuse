# AI data nodes

The `fuse/pkg/ai` package has four nodes for data work. The first three are built on structured output
([ADR-0030](adr/0030-structured-output-enforcement.md)), the last on decision models
([ADR-0048](adr/0048-decision-models.md)):

| Node | What it does |
| --- | --- |
| `ai/extract` | Pulls typed fields out of free text (emails, documents, chat messages). |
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

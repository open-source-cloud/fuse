# AI data nodes

The `fuse/pkg/ai` package has two nodes for data work, built on structured output
([ADR-0030](adr/0030-structured-output-enforcement.md)):

| Node | What it does |
| --- | --- |
| `ai/extract` | Pulls typed fields out of free text (emails, documents, chat messages). |
| `ai/transform` | Maps a record (object, list or text) to a target schema: rename, convert, normalize. |

Both return `{ "output": {...}, "usage": {...} }`. `output` always matches the field list: required
fields are present with the right type, and optional fields the model could not fill are left out
rather than guessed. If the model answers with a missing or wrongly typed field, the node asks once
more with the reason; if that also fails, the node fails with the error and the tokens spent.

## Inputs

| Input | Node | Notes |
| --- | --- | --- |
| `input` | both | Text for `ai/extract`; any record for `ai/transform` (objects are sent as JSON). |
| `fields` | `ai/extract` | List of `{name, type, description, required}`. |
| `schema` | `ai/extract` | A JSON Schema object, instead of `fields`, for nested output. |
| `outputSchema` | `ai/transform` | Same shape as `fields`. |
| `instructions` | both | Extra rules added to the system prompt, for example "amounts are in USD". |
| `provider`, `model` | both | Default to `LLM_DEFAULT_PROVIDER` and the provider's model. |
| `temperature` | both | Defaults to `0`, so the same input gives the same output. |

Field types: `string`, `int`, `float`, `bool`, `array`, `map`, `any` (default `string`). Write a
`description` for any field whose format matters (dates, codes, units): it is sent to the model.

## Nested output

A field list is flat. When the output has lists of objects, nested objects or enums, give
`ai/extract` a JSON Schema in `schema` instead of `fields`:

```json
{
  "source": "schema",
  "mapTo": "schema",
  "value": {
    "type": "object",
    "required": ["orders"],
    "properties": {
      "orders": {
        "type": "array",
        "items": {
          "type": "object",
          "required": ["id", "status"],
          "properties": {
            "id": { "type": "integer" },
            "status": { "type": "string", "enum": ["OPEN", "PAID"] }
          }
        }
      }
    }
  }
}
```

The root must be an object. The model receives the schema as written, and its answer is checked
against it, nested values included; a wrong answer gets the same single repair attempt. `$ref` works
inside the document (`#/$defs/...`); remote references are refused. Give every list its `items`,
because some providers reject a list without it.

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

# Test sets for AI steps

A test set is a list of saved examples with the answers a person expects. Run it before you change a
prompt or a model, run it again with the change, and compare the two scores.

A test calls the models for real, so it costs money. It never calls a step that sends or changes
something.

## A first test

This workflow has a step `sort`, with the function `fuse/pkg/ai/classify`, that gives a customer message
one of three labels. The test set says which step to test and what to compare:

```bash
curl -X PUT http://localhost:9090/v1/test-sets/mail -H "Content-Type: application/json" -d '{
  "schemaId": "sort-mail",
  "step": "sort",
  "checks": [{ "name": "team", "field": "output.label", "kind": "label" }]
}'
```

The examples go in apart, up to 500 per request and 5000 per set:

```bash
curl -X PUT http://localhost:9090/v1/test-sets/mail/examples -H "Content-Type: application/json" -d '{
  "examples": [
    { "id": "late-invoice", "input": { "input": "Where is my invoice?" }, "expected": { "team": "billing" } },
    { "id": "no-image", "input": { "input": "The screen is black" }, "expected": { "team": "support" } }
  ]
}'
```

Run it once as the workflow is today, and once with another model:

```bash
curl -X POST http://localhost:9090/v1/test-sets/mail/runs -H "Content-Type: application/json" \
  -d '{ "name": "today" }'
curl -X POST http://localhost:9090/v1/test-sets/mail/runs -H "Content-Type: application/json" \
  -d '{ "name": "new model", "overrides": [{ "step": "sort", "input": "model", "value": "vendor/other-model" }] }'
```

Each call answers `202` with the id of the run, which goes on in the background. `GET /v1/test-runs/{id}`
gives the score so far, and `GET /v1/test-runs/{id}/compare/{other}` sets two runs side by side.

An AI agent can do all of this over [MCP](API.md#mcp-server).

## What is tested

With `step`, only that step runs. It gets:

1. the values the workflow fixes for it on its incoming edges: the prompt, the labels, the model and the
   credentials;
2. the `input` of the example, by input name. It replaces a fixed value with the same name;
3. the `overrides` of the run, which win over both.

What the step would receive from earlier steps has to be in the example. An input name that the function
does not have is an error, so a typing mistake does not pass unseen.

Without `step`, the whole workflow runs, and `input` is what triggers it. The `field` of a check then
starts with a step id, such as `sort.output.label`. A step that ran more than once gives its last output.

### Steps with effects

A test only calls functions that are known to change nothing: `ai/*`, `data/*`, `stats/*`, `logic/*`, and the ones
that read a PDF, a spreadsheet, a zip file or a fiscal note, as long as they do not write a file. A list in the code names them, so a function
that is new, of an outside package, or not on the list is never called. That covers HTTP requests, SQL,
messages, files, approvals, sub-workflows and waits.

When a workflow reaches such a step, that branch stops there and the result lists the step in `notRun`.
To go on, give the step an output in `mocks`, for the whole test set or for one example:

```json
"mocks": { "find-customer": { "name": "Ana", "plan": "basic" } }
```

Any step can have a mock, also an AI step that is not the one in question. A sleep ends at once.

An `ai/agent` step only runs when `allowedTools` names its tools and all of them are functions that change
nothing, with no `mcpServers`, `toolBindings` or `agents`. Otherwise it needs a mock. In a test an agent
starts without earlier messages or memories, and keeps none.

## Checks

| Kind | Passes when |
| --- | --- |
| `label` | The label is the same, or the list has the same labels in any order. `null` or `[]` expects no label |
| `equals` | The JSON value is the same |
| `number` | The difference is at most `tolerance`, which is 0 when missing |
| `contains` | The answer has the expected text in it, in upper or lower case |

A test set has up to 20 checks. An example is scored by the checks that `expected` names, and passes when
all of them pass.

## The score

```json
{
  "status": "finished",
  "schemaVersion": 3,
  "report": {
    "total": 24, "done": 24, "passed": 20, "failed": 4, "errors": 0, "passRate": 0.83,
    "checks": [{
      "name": "team", "kind": "label", "scored": 24, "passed": 20, "accuracy": 0.83, "macroF1": 0.83,
      "labels": [
        { "label": "billing", "expected": 8, "truePositives": 7, "falsePositives": 3, "falseNegatives": 1,
          "precision": 0.7, "recall": 0.88, "f1": 0.78 }
      ]
    }],
    "promptTokens": 7637, "completionTokens": 641, "costUsd": 0.0018, "averageMs": 534
  }
}
```

- A **false positive** got the label and should not have it. A **false negative** should have the label
  and did not get it. Look at the one that costs you more, not only at `passRate`.
- `errors` are examples without an answer, for example because the model failed after its retries. They
  count as wrong, and as false negatives of their labels.
- `costUsd` is there when the provider reports the cost of every call, as OpenRouter does.

`GET /v1/test-runs/{id}/results?status=failed` lists each example with the expected and the actual value.

A comparison only counts the examples that both runs tried with the same content, and says how many it
left out. `fixed` and `broken` name the examples whose outcome changed. `checksChanged` warns that the
checks were edited between the two runs.

Models do not always answer the same. A difference of one or two examples between two runs may be chance:
run each side twice, or save more examples, before you decide.

## Runs

- `version` tests a saved version of the workflow. Without it the active version runs. A run keeps the
  workflow, the checks and the examples it started with.
- `overrides` apply to that run only. When you like the result, save the change in the workflow.
- `concurrency` is how many examples run at the same time, 1 to 20, and 4 when missing. A replica runs at
  most 20 examples at a time over all runs.
- A run whose replica stops goes on in another one, from the examples without a result. After a crash that
  takes about a minute, and needs a replica to start or someone to read the run.
- A run writes no workflow execution, sends no failure notice and does not count in the concurrency limits
  of the workflow.

The [spending limits](AI-DATA.md#spending-limits) apply. The limit per run counts for each example. Tests
count in the same day and month as the real runs of the workflow, so a large test can use up its budget
for the day. When a limit per day or month is reached, the run ends as `failed` and the examples left are
not scored. Start another run when there is budget again.

## What is stored

Examples, mocks and answers are JSON in the object store, under `test-sets/{id}/`. The database has the
checks, the scores and the hash of each piece of content. They are kept until you delete the test set,
with all of its runs. Examples can hold personal data, so prefer made-up or masked ones.

## Not covered

- Checks by another model (LLM as judge) and by similarity of meaning.
- Making an example out of a past execution.
- Sub-workflows. Test them with a test set of their own.

See [ADR-0083](adr/0083-test-sets-for-ai-steps.md) for the reasons.

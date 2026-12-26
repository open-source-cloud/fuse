# Start after another workflow

A schema with an `event` trigger starts when the run of another workflow ends. Use it to go on with the
result of an import, or to react to a failure with more than a message. The workflow that ends does not
know who follows it. The design is in [ADR-0113](../adr/0113-workflows-that-follow-others.md).

```json
"triggerConfig": {
  "type": "event",
  "event": {
    "eventType": "workflow.completed",
    "workflows": ["import-orders"],
    "filter": "output.total > 0",
    "environment": "production"
  }
}
```

## Fields

| Field | Meaning |
| --- | --- |
| `eventType` | `workflow.completed`, `workflow.failed`, `workflow.cancelled`, or `workflow.ended` for any of the three |
| `workflows` | Schema ids of the workflows to follow, at most 100. Without it, every workflow of the engine |
| `filter` | [Expression](https://expr-lang.org/docs/language-definition) over the input below. The workflow only starts when it is true |
| `environment` | Secret and credential environment for the runs |

A schema that is saved, changed or loses its trigger takes effect within 30 seconds, on every replica.

## What the workflow gets

The input of the first step, read as `start.output` when that step is `start`:

| Field | Value |
| --- | --- |
| `workflowId`, `schemaId`, `workflowName` | The run that ended, and its workflow |
| `status` | `finished`, `error` or `cancelled` |
| `environment` | Where that run ran |
| `output` | The result of the run when it finished, as in `GET /v1/workflows/{workflowID}/status` |
| `nodeId`, `error` | The step that failed and why |
| `metadata` | The [`runMetadata`](../API.md#run-metadata) of the run |
| `depth` | How many workflows in a row were started by the end of the one before |

`output`, `nodeId`, `error` and `metadata` are only there when `workflows` names the workflow. A workflow
that follows all of them learns that a run ended, and not what was in it.

## Workflows that follow each other

- The end of a workflow never starts the same workflow.
- When A follows B and B follows A, the engine stops after 10 workflows in a row and logs an error.

## Good to know

- The event is kept in the memory of the replica where the run ended, and it is told at most once. When
  that replica stops at that moment, nothing starts. For a notice that must arrive, use
  [`onFailure`](../FAILURE-NOTICES.md) or [`onEnd`](../RUN-END-NOTICES.md), which are kept in the database.
- A run that failed, was retried by hand and ended again counts as another end.
- The runs of sub-workflows, of failure notices and of other events count too.
- Test runs of a [test set](../AI-TESTS.md) start nothing.
- A workflow that is [turned off](../API.md#turn-a-workflow-off-and-on) starts nothing, and the ends that
  pass meanwhile are not run later.

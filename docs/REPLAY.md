# Replay executions

A replay runs an ended execution again, from any step. Steps before that one do not run: the replay
uses the results they had. You can change the input, use a newer version of the workflow, and replay
many executions at once.

A replay is a new execution with its own ID. The original does not change. `GET /v1/workflows/{id}` of a
replay has the original in `replayOf`.

## Which steps have effects again

Read this before you replay a workflow that sends e-mails, charges a card or writes to another system.

- **Steps before the start do not run.** An e-mail they sent is not sent again, an approval is not asked
  again, a wait does not wait, a sub-workflow does not start.
- **The start and every step after it run again, with their effects.** To leave one out, put it in
  `keepResults`: it keeps the result it had, and the steps after it use that result.
- **Everything around the steps works as in any execution**: failure notices, events, traces and AI
  spending limits.

Fuse does not know which steps have effects. Ask first with `dryRun`:

```bash
curl -X POST http://localhost:9090/v1/workflows/$ID/replay \
  -d '{"fromNode": "calculate-tax", "keepResults": ["send-email"], "dryRun": true}'
```

```json
{
  "sourceWorkflowId": "550e8400-e29b-41d4-a716-446655440000",
  "schemaId": "invoices",
  "version": 4,
  "environment": "default",
  "start": ["calculate-tax"],
  "reused": ["trigger", "download", "send-email"],
  "run": ["calculate-tax", "save"],
  "dryRun": true
}
```

`run` lists every step that can run. A step behind a condition only runs when the condition is true.

### Steps that were undone

An execution that failed can have [undone](UNDO.md) some of its steps. What they did is gone, so their
results are not used again: `fromFailed` starts at the first of them, and a start after one of them, or
`keepResults` with one of them, is refused. A replay that fails undoes only the steps it ran itself.

## Replay one execution

`POST /v1/workflows/{workflowID}/replay`. All fields are optional. Without any, the whole execution runs
again with its original input.

| Field | Meaning |
| --- | --- |
| `fromNode` | Step to start from. The trigger when it is empty. |
| `fromFailed` | Start from the steps that failed, instead of `fromNode`. |
| `input` | Fields to replace in the input of the step it starts from. The other fields stay. |
| `keepResults` | Steps after the start that keep their result instead of running again. |
| `version` | `active` (default) is the version in use now. `original` is the version the execution ran on. A number is that version. |
| `dryRun` | Answer with the plan and start nothing. |
| `idempotencyKey` | Two requests with the same key start one replay. |

The answer is `202` with the new `workflowId`. An unknown field is refused, so a misspelled option cannot
run more than you meant.

The replay runs in the environment of the original, with the credentials as they are now.

### A newer version of the workflow

This is the usual way to fix a mistake: save the corrected workflow, then replay from the step that
changed. Steps are matched by their ID. A step that is new, or that failed before, has no saved result,
so it runs, and so does everything after it. If the start cannot be reached with the saved results, for
example because it is on a branch that the execution did not take, the request is refused and says why.

### Loops

Replay a `system/foreach` from the loop itself. It runs all its items again. A step inside the loop
cannot be the start.

## Replay many executions

`POST /v1/replays` takes the same options, one schema, and which of its executions to replay:

```bash
curl -X POST http://localhost:9090/v1/replays -d '{
  "schemaId": "invoices",
  "status": "finished",
  "from": "2027-01-04T00:00:00Z",
  "to": "2027-01-11T00:00:00Z",
  "fromNode": "calculate-tax",
  "keepResults": ["send-email"],
  "dryRun": true
}'
```

Choose them by `status` (`finished`, `error`, `cancelled`, or empty for any of them), `from` and `to`, or
list them in `workflowIds`. A filter leaves out sub-workflows and executions that are replays themselves.
A batch has at most 10,000 executions. With `dryRun` the answer is how many were selected and the first
100.

Without `dryRun` the answer has a `batchId`. The version is fixed at that moment, so a change you save
later does not split the batch.

- `GET /v1/replays/{batchID}` returns the counts (`pending`, `running`, `finished`, `failed`, `cancelled`,
  `skipped`, `notStarted`, `deleted`) and 100 executions at a time. Pass `nextAfter` as `?after=` for more.
- `POST /v1/replays/{batchID}/cancel` stops starting new ones. Those that run go on.

`REPLAY_CONCURRENCY` (default `5`) is how many replays of one batch run at a time, on all replicas
together. A limit in the workflow's own `concurrency` applies too. If a replica stops, another one
continues the batch, and no execution is replayed twice.

An execution that cannot be replayed is `skipped` with a `reason`, and the batch goes on.

## From an AI agent

The [MCP server](API.md#mcp-server) has the same calls as tools: `replay_workflow`, `replay_workflows`,
`get_replay_batch` and `cancel_replay_batch`.

## Executions that were deleted

A replay needs the data of the original. After `EXECUTION_RETENTION` that data is gone, and the replay
answers `404`. In a batch the execution is `skipped`. There is no way to bring it back, so set a retention
that covers how far back you may have to correct something.

A replay copies what it needs when it is created. It keeps working if the original is deleted later. A
batch that ended is deleted after the same period.

## Limits

- A workflow that declares its [input](WORKFLOW-APIS.md) checks the input of a replay too, also when the
  replay starts at a later step. One that does not fit the version you replay on answers `400`, and in a
  batch the execution is `skipped`.
- `original` needs the version the execution ran on. Executions from before this feature do not have it:
  choose the version by number.
- The memory driver does not record versions or times: `original`, `from` and `to` need a database.
- An execution still running cannot be replayed. Cancel it first.
- Replaying a sub-workflow by its own ID runs it alone. It does not report back to the parent.

The decision and its reasons are in [ADR-0080](adr/0080-replay-past-executions.md).

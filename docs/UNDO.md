# Undo steps when a workflow fails

A workflow that books a hotel and then fails to charge the card leaves a booking nobody wants. Give the
step an `undo`, and Fuse runs it when the workflow fails. This is also known as the saga pattern.

```json
{
  "nodes": [
    { "id": "start", "function": "fuse/pkg/debug/nil" },
    {
      "id": "book",
      "function": "acme/hotel/book",
      "undo": {
        "function": "acme/hotel/cancel",
        "input": [{ "source": "flow", "variable": "book.bookingId", "mapTo": "bookingId" }]
      }
    },
    { "id": "charge", "function": "acme/cards/charge" }
  ]
}
```

Steps without `undo` are left as they are. A workflow where no step has one behaves as before.

## When steps are undone

When the execution is about to end because:

- a step failed, with no tries left and no `onError` edge to handle it;
- it reached its total timeout;
- someone cancelled it.

A failure that an `onError` edge handles undoes nothing, because the workflow goes on.

The last step to end is undone first, then the one before it, one at a time. That holds across parallel
branches too. A step that ran several times, in a loop, is undone once for each time, with the values of
that time.

Until the last step is undone the execution stays `running` and keeps its concurrency slot. Then it
gets its final state, and only then do the [failure notice](FAILURE-NOTICES.md) and the
`workflow.failed` event go out.

## Fields

| Field | Meaning |
| --- | --- |
| `function` | The function that undoes the step. `system/subworkflow` runs a whole workflow. |
| `input` | The input, mapped like the input of an edge. It can read the output of the step and of the steps before it, secrets and credentials. |
| `retry` | How often to try again, like the `retry` of a node. By default 3 more times, with a growing pause. |
| `timeout` | The limit of one try. By default 5 minutes. A sub-workflow has none unless you set it. |
| `evenIfFailed` | Also undo the step when it failed, or when nobody knows how it ended. Off by default. |

`undo` does not go on `system/sleep`, `system/wait`, `system/resume` and `system/foreach`: put it on the steps that do
something. Those three, `system/respond`, an approval and an AI agent cannot be the function that undoes.
Saving such a workflow fails, and `POST /v1/schemas/{schemaID}/validate` says where.

## Write an undo that can run twice

Fuse writes to the journal before and after each undo. After a restart, what was undone is not undone
again. One exception cannot be avoided: when the engine stops while the function runs, Fuse cannot
know if it did its work, so it runs again, with the same [key](GUARANTEES.md#how-a-repeated-step-does-its-work-once). So make the function accept a second
call: cancelling a booking that is already cancelled must be a success.

`fuse/pkg/http/request` succeeds with any answer, also `404` or `500`. To be sure that the other side did
it, use a sub-workflow that checks the status.

## When it is not clear what a step did

A step that reached its timeout, or that was cut off, may have done its work or not. Fuse does not guess:
it leaves the step alone and names it in the error of the execution. With `evenIfFailed` it runs the undo
all the same. Use it when the undo does no harm if there is nothing to undo.

A step that is still running when the execution fails is waited for, up to its own timeout and at most 5
minutes, and undone if it worked. An agent or an approval is not waited for.

A step that waits for a [worker](WORKERS.md) and that none took yet is withdrawn: it never ran. One that a
worker has is waited for like any other, and after that the worker can no longer answer it. A worker can
also run the function that undoes a step.

## When an undo fails

After its last try the step counts as not undone, and Fuse goes on with the others. The execution ends in
`error`, also when it was cancelled, and the error says what is left:

```
card refused; could not undo: book
```

So a [failure notice](FAILURE-NOTICES.md) tells you what to fix by hand.

## Cancel

A cancel undoes the finished steps first. To leave them as they are, send `skipUndo`:

```bash
curl -X POST http://localhost:9090/v1/workflows/$ID/cancel -d '{"skipUndo": true}'
```

The same call stops an execution that is undoing its steps. The one in progress may still take effect,
and the others stay as they are.

## Sub-workflows

A sub-workflow that fails undoes its own steps. One that finished is not undone by itself: give the
`system/subworkflow` step of the parent an `undo`. When the parent fails while a sub-workflow runs, the
sub-workflow is cancelled and undoes its steps first.

An undo that starts a workflow which is [turned off](API.md#turn-a-workflow-off-and-on) or deleted fails, as
a step does. The other steps are still undone, and the execution ends in error.

## Replay and retry

- **Retry** of the failed step answers `409` once any undo started, because the steps before it are no
  longer done. Use a replay, or a retry `from-scratch`.
- A [replay](REPLAY.md) runs the undone steps again and never reuses their results. With `fromFailed` it
  starts at the first step that was undone. Ask with `dryRun` first.
- A step that could not be undone keeps its result, because what it did is still there.
- A replay that fails undoes only the steps that it ran itself, not those of the original.

Steps after an undone one run again too, also those without an `undo`. Keep one from repeating with
`keepResults`.

## See what happened

`GET /v1/workflows/{workflowID}/trace` has an `undo` in each step that has one to show:

```json
{
  "functionNodeId": "book",
  "status": "completed",
  "undo": {
    "execId": "000001a2-aba0-8000-bb83-038e417de639",
    "function": "acme/hotel/cancel",
    "status": "undone",
    "attempt": 1,
    "input": { "bookingId": "b-1" },
    "startedAt": "2026-12-25T05:15:22Z",
    "completedAt": "2026-12-25T05:15:26Z"
  }
}
```

| `status` | Meaning |
| --- | --- |
| `running` | It is being undone |
| `undone` | Done |
| `failed` | It could not be undone; `error` says why |
| `unknown` | Nobody knows if the step did its work, so it was left alone |
| `stopped` | Someone stopped the undoing first |

The log has a line when the undoing starts, for each step, and at the end. Inputs, results and error
messages are only in the trace, never in the log.

The reasons are in [ADR-0095](adr/0095-undo-steps-of-a-failed-execution.md).

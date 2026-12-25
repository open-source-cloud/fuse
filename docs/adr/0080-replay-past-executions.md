# 0080. A replay is a new execution that starts with saved results

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A failed execution can be retried from the step that failed ([ADR-0022](0022-retry-and-error-handling-model.md)).
An execution that finished with a wrong result cannot: a corrected workflow has to be triggered again,
and repeats slow, paid or visible steps that were right. How can any ended execution run again from a
chosen step, one or thousands at a time?

## Decision Drivers

- History is never rewritten. The journal is append only ([ADR-0010](0010-durable-execution-journal-and-replay.md)).
- An effect, such as an e-mail, is repeated only when the person asked for that.
- It works on a newer version of the workflow, on PostgreSQL and MySQL, and with several replicas.
- Executions are deleted after a period ([ADR-0056](0056-execution-retention.md)).

## Considered Options

- Rewind the original execution and run it again from the step.
- A new execution that reads results from the original while it runs.
- A new execution that starts with a copy of the results it uses.

## Decision Outcome

Chosen option: **a new execution with a copy of the results**. The original stays as evidence, and it can
be deleted without breaking the replay.

**Journal.** The replay starts with entries of three new types: `replay:input` (the trigger input),
`replay:start` (the step to start from, with the input to replace) and `replay:result` (a saved result).
When the engine reaches a step with a saved result, it completes the step with it and does not call the
function. Threads, joins, conditions and `onError` edges are decided by the same code as always. The
workflow row, its journal and its origin are written in one transaction, because a row without its journal
would run as an ordinary execution.

**Plan.** Before anything is saved, the engine runs the graph in memory with the saved results. This finds
out if the start is reached, and which steps run. A saved result that comes after a step that runs is
dropped, because it was made from old data.

**Effects.** The engine cannot know which functions have effects, so the rule is by position: nothing
before the start runs, the start and everything after it runs. `keepResults` leaves a later step out.
`dryRun` shows both lists first. Inputs of steps are computed again from the mappings, not copied, since
the journal holds secrets only as `***`.

**Versions.** `workflows.schema_version` records the version an execution starts with. A replay is tied to
its version when it is loaded. Other executions still follow the active version.

**Deleted data.** A replay of a deleted execution is refused with that reason. Keeping data longer for
replays would defeat the retention period.

**Batches.** `replay_batches` and `replay_batch_items` hold the request and the executions. A runner on
every replica claims items while it holds a lock on the batch row, so the limit (`REPLAY_CONCURRENCY`)
holds for all replicas together. The ID of the replay is decided at the claim. If a replica stops halfway,
the next one uses the same ID, and the unique key stops a second replay.

### Consequences

- Good: a corrected workflow can be applied to past executions without repeating what was right.
- Good: a replay can be replayed, retried, cancelled and traced like any execution.
- Bad: results are copied, so a replay uses storage again.
- Bad: the start and the steps after it repeat their effects unless the person leaves them out.
- Bad: a step inside a `foreach` cannot be the start, because its results belong to one item.
- Neutral: during a rolling deploy, a replica on the old version ignores the new entries. If it took over a
  replay it would run every step. The replica that creates a replay also claims it, so this needs that
  replica to stop at that moment. Finish the deploy before starting a batch.

## More Information

`internal/workflow/replay.go`, `internal/services/replay_service.go`, `internal/actors/replay_runner.go` and
`internal/repositories/*/replay.go`. Both databases pass the same tests in
`internal/repositories/repotest/replay.go`. How to use it: [REPLAY.md](../REPLAY.md).

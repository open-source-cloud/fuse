# 0095. Undo the steps of a failed execution

- Status: Accepted
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

When a step fails, what the steps before it did stays done: a booking, a charge, a file. An `onError` edge
([ADR-0022](0022-retry-and-error-handling-model.md)) can lead to steps that clean up, but
the author has to draw one path for each step that can fail, and none of them runs on a cancel or on the
total timeout. How does a workflow undo what it did, also when the engine restarts in the middle?

## Decision Drivers

- An undo never runs twice where the engine can avoid it.
- Nobody is told that all is undone when it is not.
- Workflows without an undo do not change.
- The journal stays the only source of truth for a restart.

## Considered Options

- **A. An `undo` on the step**, run by the engine in reverse order.
- **B. A second graph for failures**, drawn by the author.
- **C. A workflow started on failure**, like a failure notice.

## Decision Outcome

Chosen option: **A**. The author says how to undo a step next to the step, and the engine knows which
steps ran, in which order and with which values.

**When.** The execution is about to end in `error`, on its total timeout or as `cancelled`. An `onError`
edge comes first: if one takes the failure, nothing is undone. The state stays `running`, with the claim and
the concurrency slot, until the last undo ended. The final state, the failure notice
([ADR-0057](0057-failure-notices.md)) and the event come after, once.

**Order.** Strictly the reverse of the order in which the steps ended, one at a time, across parallel
branches and loop iterations. Each execution of a step is undone, with the outputs as they were then.

**Unclear steps.** A step that timed out or was cut off may have worked. It is left alone and named in the
error, unless it has `evenIfFailed`. Steps still running are waited for, at most 5 minutes, because their
result says if there is something to undo. Agents and approvals are not waited for.

**A failed undo.** It has its own retry. After the last try the engine goes on with the other steps, and
the execution ends in `error`, also after a cancel, with the names of the steps that are left.

**Restart.** Entries of the type `undo:*` in the journal say what was started and what ended. A finished
undo never repeats. One that ran in the dead process runs again with the same exec ID. One that an outside
worker accepted keeps waiting, and a sub-workflow is found again by its ID.

**Sub-workflows.** A child that fails or is cancelled undoes its own steps. A finished child is undone by
the `undo` of the parent's step.

**Replay** ([ADR-0080](0080-replay-past-executions.md)). The result of an undone step is not reused. A
replay undoes only the steps it ran itself. A manual retry of an execution that undid steps is refused.

**Storage.** The journal has the new entry types, and `execution_trace_undos` has one row for each undo
in a trace (MySQL migration 27, PostgreSQL 37).

### Consequences

- Good: a cancel and a timeout clean up too, and the error says what a person still has to fix.
- Bad: an execution can stay `running` for a while after it failed, and holds its slot.
- Bad: at least once. An undo has to accept a second call after a crash in the middle of the first.
- Bad: one undo at a time is slow with many steps. Order matters more than speed here.
- Neutral: a cancel now undoes steps by default. `skipUndo` leaves them, and stops an undoing.
- Neutral: replicas of an older version do not know the new journal entries. Do not use `undo` until all
  replicas run the new version.

## Pros and Cons of the Options

### B. A second graph for failures

- Good: any logic is possible.
- Bad: the author has to find out which steps ran. That is the part that goes wrong.

### C. A workflow started on failure

- Good: almost nothing to build.
- Bad: the same as B, and it knows the outputs of the steps only if the author passes them on.

## More Information

- [How to use it](../UNDO.md)
- `internal/workflow/undo.go`, `internal/actors/workflow_undo.go`, `internal/workflow/replay_undone.go`

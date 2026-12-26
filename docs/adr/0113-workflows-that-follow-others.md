# 0113. Workflows that follow others, and a start step

- Status: Accepted
- Date: 2026-12-26
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Two gaps in how workflows start:

- The `event` trigger did not work in practice. It read the schemas only when the engine started, so a
  trigger saved later never fired. A schema that followed every workflow would start itself without end.
  The event had no result and no error, so the next workflow had to ask the API for them.
- A workflow that a person or the API starts often begins with `fuse/pkg/debug/nil`, a debug function,
  because the first node needs one.

How does a workflow start after another one, and what is its first step when it has no work of its own?

## Decision Drivers

- A trigger saved now must work now, on every replica.
- Two workflows that follow each other must not run forever.
- One engine can serve several teams. A workflow must not read the results of the others by accident.
- No new kind of trigger when one that exists can do it.

## Considered Options

- **A. Repair the `event` trigger**, with the events in memory as they are.
- **B. The same, with the events in the database**, claimed by one replica as the run end notices are.
- **C. A `system/run-workflow` step** at the end of the first workflow.

## Decision Outcome

Chosen option: **A**.

- The schemas are read again every 30 seconds when something changed, as the queue and e-mail triggers do.
- `workflows` names who is followed. Only then does the input have the result, the error and the metadata.
  A console that serves several teams can refuse a trigger that names nobody.
- `workflow.ended` covers the three results with one trigger.
- The end of a workflow never starts the same one, and a chain stops at 10. The count travels in the input
  of each run, so it also works across replicas and restarts.
- The end of a run counts by its place in the journal, as in
  [ADR-0099](0099-run-end-notices.md): a manual retry that ends again is another end.
- `system/start` is a step that does nothing. `fuse/pkg/debug/nil` stays and does the same.
- There is no `manual` trigger. A workflow without a trigger already starts only when a person or the API
  asks, and its `input` contract says what to ask for.

### Consequences

- Good: chains and reactions to failures need no change in the workflow that ends.
- Good: nothing is written to the database for a run that nobody follows.
- Bad: a replica that stops between the end of a run and the start of the next loses the event. The notices
  of ADR-0057 and ADR-0099 are there for what must arrive.
- Bad: naming a workflow gives its result to whoever can save schemas in that engine.
- Neutral: a schema that already used `event` works without changes, and no longer starts from its own end.

## Pros and Cons of the Options

- **B** loses nothing, but writes a row for each end of a run and needs a claim and a cleanup. It can come
  later behind the same trigger.
- **C** works today with `system/subworkflow`, but the first workflow has to know the next ones, and it
  does not cover a failure.

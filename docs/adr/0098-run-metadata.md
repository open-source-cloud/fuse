# 0098. Run metadata to find runs by business values

- Status: Accepted
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Runs can be listed by workflow, state and time. Whoever operates many workflows asks other questions:
which runs of this product failed today, or what happened to this customer's order. The answer is in
the input of each run, which is stored as one document and cannot be searched. How does a run become
findable by the values that matter to the business?

## Decision Drivers

- The filter must use an index. The list of runs grows with every trigger.
- No JSON columns, and one value per row.
- The author of the workflow decides what is kept. An input can hold personal data or secrets.
- A mistake in a label must not stop the run it describes.

## Considered Options

- **A. Named values declared in the schema.** The engine computes them from the input and stores them in
  their own table.
- **B. Labels sent by the caller.** The trigger request carries them.
- **C. Search in the stored input.** Full text or JSON functions of the database.

## Decision Outcome

Chosen option: **A**.

- `runMetadata` in the schema holds up to 10 names. Each value is text with `{{ }}` expressions over the
  trigger input, the same language as the concurrency key.
- The values are computed when the run is accepted and stored in `run_metadata`, one row per value, with
  an index on name and value.
- The list of runs takes `meta.NAME=value`. Several filters must all match, and the match is exact.
- A value that is empty or cannot be computed is left out with a warning in the log. The run goes on.
- Values are cut to 255 characters.
- The list also filters by environment and by text of the error, and returns both.

### Consequences

- Good: schedules, webhooks and e-mail triggers get the values too, because no caller has to send them.
- Good: the expressions are checked when the workflow is saved.
- Bad: runs that already exist have no metadata, and a change in the schema does not reach them.
- Bad: only the input can be used. A value that a step finds out cannot be kept.
- Bad: the filter by error text reads the errors of the failed runs that pass the other filters. It has
  no index, so it should come with a period or a workflow on a large table.
- Neutral: the values are stored as plain text and go away with the run, when the
  [retention](0056-execution-retention.md) deletes it.
- Neutral: the daily totals of [ADR-0100](0100-ai-spend-report.md) keep the values for longer than the runs.
- Neutral: a sub-workflow uses its own schema and does not inherit the values of its parent.

## Pros and Cons of the Options

- **B** needs a change in every caller, and a schedule or an e-mail has no caller to change.
- **C** needs no declaration, but it is slow or different in each database, and it makes every field of
  every input searchable, also the ones that should not be.

## More Information

- [Runs in the API](../API.md#run-metadata)

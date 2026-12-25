# 0100. What AI nodes spent, always recorded and shown by the API

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

[ADR-0058](0058-ai-spending-limits.md) counts what AI nodes cost, but only while a limit applies, and only
to stop them: nothing returns the count. Whoever runs workflows for several products or clients needs to
know what each one costs, also without a limit. Where does that number come from?

## Decision Drivers

- The number must be there for every run, not only for those with a limit.
- Recording must not break a workflow that has no limit.
- An unknown cost must show as unknown, not as zero.
- The totals of a month must stay after the retention ([ADR-0056](0056-execution-retention.md)) deletes its
  runs.

## Considered Options

- **A. Record always, and keep daily totals by schema and by run metadata.**
- **B. Add up the cost of the runs when asked**, from the totals by run.
- **C. Send metrics to a monitoring tool** and read the cost there.

## Decision Outcome

Chosen option: **A**.

- Every call of a run is recorded. Limits only decide whether a call is refused.
- Without a limit nothing fails: a model without a price runs as before, and an error while recording goes
  to the log. With a limit the rules of ADR-0058 stay.
- A call with an unknown cost is counted in `unpriced_calls`, beside the cost.
- `ai_daily_metadata_spend` has a row per day, schema, name and value of the run metadata
  ([ADR-0098](0098-run-metadata.md)). The engine reads the values from the run when it records the call.
- `GET /v1/ai/spend` adds up a period by schema, day or one value, and can filter by one value. The answer
  has a total, so what belongs to no value shows as the difference.

### Consequences

- Good: a cost per product or client with no work in the workflows besides `runMetadata`.
- Good: a limit set in the middle of a month starts from the real count.
- Bad: one more transaction for each model call where no limit is set. It is small next to the call.
- Bad: two values cannot be combined, such as one client in one product. That needs a row per combination.
- Bad: a value that is different in every run makes a row per run, and nothing deletes them.
- Neutral: this is an estimate for operators and not a bill. ADR-0058 lists where it differs.
- Neutral: free models are not recorded.

## Pros and Cons of the Options

- **B** needs no new table, but the totals disappear with the runs.
- **C** costs the engine nothing, but it needs another tool, and a value per client is a bad label for
  metrics.

## More Information

- [What was spent](../AI-DATA.md#see-what-was-spent)
- Code: `internal/spend`, `internal/repositories/spend.go`, `internal/handlers/ai_spend.go`.

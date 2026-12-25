# 0064. Inputs of the wrong type fail the node

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

When a mapped value did not fit the type of an input, the engine wrote a log line, dropped the value
and ran the function without it. `logic/sum` given the text "five" finished as a success with 0. The
caller got a wrong answer and nothing in the trace said why.

## Decision Drivers

- A wrong result must not look like a right one.
- Conversions that work today keep working.
- The answer is the same after a restart.

## Considered Options

- **A. Fail the node before its function runs** (chosen).
- **B. Pass the raw value to the function.** Each function would have to check its own inputs.
- **C. Keep dropping the value and add a warning to the trace.** The result stays wrong.

## Decision Outcome

Chosen: **A.** The checks stay the same: `typeschema.ParseValue` and `ValidateInputMapping`. When one
of them refuses a value, the step fails with an error that names the node, the input, the expected
type and the type received. It does not include the value, which can be private.

- An `onError` edge catches it, like any other failure.
- The node's retry policy is skipped: the input would be the same.
- The error is saved in the journal with the start of the step, so a resumed workflow does not run
  the step without the value.
- A missing or null value is not an error. The function sees the input as missing, as before.

### Consequences

- Good: a wrong type is visible in the trace and in the workflow status.
- Bad: a workflow that relied on the silent drop now fails, until its mapping is corrected.
- Neutral: a mapping to an input the function does not have, and a secret that does not resolve, are
  still skipped with a log line.

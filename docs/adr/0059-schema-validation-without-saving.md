# 0059. Schema validation with errors and warnings, without saving

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A save checks a schema and stops at the first problem. It also accepts schemas that a run then gets
wrong: an input of the wrong type fails its node
([ADR-0064](0064-inputs-of-the-wrong-type-fail-the-node.md)), and with only a log line an input the
function does not have is dropped and a condition on a node that has none is ignored. People and agents that write workflows need to know all of this before a save.

## Decision Drivers

- Every problem at once, each with its place in the JSON.
- The answer must agree with what a save and a run do.
- Schemas that are saved today must still be accepted.

## Considered Options

- A `dryRun` flag on the save.
- A separate check with errors and warnings.
- Making the save refuse everything the check finds.

## Decision Outcome

**A separate check**, `POST /v1/schemas/{schemaID}/validate`, also in the CLI, the Go SDK and as the
MCP tool `validate_schema`. An error is what a save refuses. A warning is what a save accepts and a
run gets wrong. `valid` only speaks of errors. The save itself does not change.

The check reuses the engine's rules: the validate tags, the static input rules, `NewGraph`,
`ValidateInputMapping` and the type conversions of a run.

### Consequences

- Good: an agent can fix a whole schema in one or two calls.
- Good: a test compares the check with a save, for the examples and for broken schemas.
- Bad: a new way for a run to go wrong without failing needs a new warning here.
- Bad: what depends on the environment or on the data of a run cannot be checked.

## Pros and Cons of the Options

- **`dryRun` flag**: no new route, but the answer of a save has no place for a list of problems.
- **Refusing on save**: the strongest, but it breaks schemas that are saved today.

## More Information

Code: `internal/workflow/schema_check.go` (errors), `schema_check_run.go` (warnings). Guide:
[API](../API.md#validate-schema).

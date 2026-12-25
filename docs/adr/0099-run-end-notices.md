# 0099. Signed notices when a run ends

- Status: Accepted
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A system that shows or follows runs has to ask for their state again and again, because the engine only
tells about failures ([ADR-0057](0057-failure-notices.md)). How does the engine tell another system that a
run ended, whatever the result?

## Decision Drivers

- The receiver must be able to tell that the message came from this engine and was not changed.
- A restart or a crash must not lose a notice.
- A system that follows every run must not depend on each workflow author to include it.
- A slow or broken receiver must not hold back the runs or the failure notices.

## Considered Options

- **A. A separate list of signed webhooks**, `onEnd` in the schema and one in the engine, on the machinery
  of the failure notices.
- **B. More events in `onFailure`**, with the same channels and rules.
- **C. A stream of events** that the other system reads, over SSE or a message broker.

## Decision Outcome

Chosen option: **A**.

- Only webhooks. The receiver is a program, and the other channels are for people.
- The signature follows Standard Webhooks, which many products use and has libraries. The secret is
  required, so there is no unsigned notice by accident.
- `RUN_END_NOTIFY` adds to `onEnd` and does not replace it. This is the opposite of `onFailure`: a workflow
  with its own list must still reach the console that follows all of them.
- An end is stored under the run and its place in the journal, before the final state. A crash repeats the
  same place, so it adds nothing. A manual retry ends in a later place, so it is told again. The failure
  notices keep one per run.
- The code that waits, claims, tries again and looks for abandoned notices is shared by both kinds. Each
  kind has its own limit of simultaneous sends, so one cannot block the other.
- The message has the state, the error and the metadata, not the result. The result can be large or
  private, and the API has it.

### Consequences

- Good: a console learns about every run with one setting.
- Good: the same `webhook-id` in every attempt lets the receiver drop repeated ones.
- Bad: delivery is at least once and without order.
- Bad: a receiver that is away for more than about 73 minutes misses notices and has to list the runs.
- Bad: each run with a destination costs a few more writes to the database.
- Bad: a run started by a notice sends none, so a console does not hear about those runs.
- Neutral: only the end is told. The start of a run and its steps are not.

## Pros and Cons of the Options

- **B** reuses one field, but its rules are the wrong ones here: once per run, replaced by the list of the
  workflow, and not signed.
- **C** gives order and catching up, but the receiver has to stay connected or everyone has to run a
  broker.

## More Information

- [Run end notices](../RUN-END-NOTICES.md)
- [Standard Webhooks](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md)

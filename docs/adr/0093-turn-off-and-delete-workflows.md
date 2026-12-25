# 0093. Workflows are turned off and deleted by a mark, checked where a run starts

- Status: Accepted
- Date: 2026-12-25
- Deciders: FUSE maintainers

## Context and Problem Statement

A saved workflow could not be stopped or removed. To keep it from running, people saved it without its
trigger, which lost the trigger, or removed its row by hand, which broke past executions. A workflow
starts in many ways: a request, a schedule, a webhook, an event, a queue, an e-mail, a chat, A2A, another
workflow or an agent. Each replica keeps schedules, consumers and routes in memory.

## Decision Drivers

- Off means off for every trigger and on every replica, also those that did not get the request.
- Whoever asks for a run learns that it did not start.
- Executions that exist go on, and past ones can be read and replayed.
- No message or time is used up for a run that does not start.
- PostgreSQL and MySQL, without JSON columns, and no extra query for each execution.

## Considered Options

- **A. Marks on the schema, checked at each source of runs** (chosen).
- **B. One check in the workflow supervisor.** It is a single place, but it runs after the answer: a caller
  gets the id of a run that never exists, a queue message is gone and a time of the schedule is used up.
- **C. Tell all replicas to drop the triggers.** Notices between replicas are optional and can be lost
  ([ADR-0065](0065-node-discovery-is-optional-and-only-carries-notices.md)).
- **D. Delete the rows of a schema.** Executions point at their version, so either their history goes too
  or they cannot be read.

## Decision Outcome

Chosen: **A.** `graph_schemas` gets `disabled_at`, `disabled_reason` and `deleted_at`. The state is read
with the row that a start reads anyway.

**Checks.** The code that saves an accepted run refuses a workflow that is off. That covers requests, chat,
A2A, webhooks, schedules and retries from scratch. Queues, e-mails, events, sub-workflows and agents check
right before they start a run. So a replica that still has an old route or consumer starts nothing. Those
that keep something for each schema drop it at their next sync, at most 30 seconds later. Two of them act
at once. A queue consumer stops at its first message and gives it back, so that it does not end in the dead
letter queue. A schedule is checked before its cursor moves, so no time is used up.

**Existing executions go on.** Turning off is about new work. Stopping work halfway is a cancel, which
exists. A replay and a retry from the failed step are explicit requests about a past execution, and stay
possible. A trigger for an execution that is saved is accepted also when its schema was deleted since.

**Turning on.** The cursor of the schedule moves to now before the workflow is on, so that no replica takes
the time in between for missed runs. A paused schedule keeps its cursor and stays paused.

**Deleting.** A deleted schema is not found by its id and is not in the list, but its versions are. Saving
the same id brings it back as the next version, turned on, so version numbers stay unique. It is refused
while another active workflow names it as a sub-workflow or an agent, unless the caller forces it.

### Consequences

- Good: every trigger obeys on all replicas without notices between them.
- Good: turning off is undone with one call, and nothing is lost in between except the times of the
  schedule and the events.
- Bad: each new kind of trigger has to check the state. Those that save a run through `WorkflowAcceptor`
  get it for free.
- Bad: a run that is accepted in the same instant as the change can still start.
- Bad: a deleted schema keeps its rows and definitions. Nothing removes them yet.
- Bad: only names written in the schema count as use. A name computed by a step, or a call to a webhook,
  is not seen.
- Neutral: a replica of an earlier version does not know the marks. While both versions run side by side,
  the old one can still start a workflow that is off.

## More Information

`internal/services/schema_switch.go` changes the state, `newExecutionRefusal` in
`internal/actors/trigger_schemas.go` is the check of the actors, and
`internal/repositories/repotest/graphs.go` tests every database. The API is in
[Turn a workflow off and on](../API.md#turn-a-workflow-off-and-on).

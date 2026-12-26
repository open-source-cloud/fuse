# 0109. Wait for an answer by a key

- Status: Proposed
- Date: 2026-12-26
- Deciders: Gustavo Bertoi

## Context and Problem Statement

`system/wait` stops a workflow until someone answers with the ID of the wait. A person who answers by WhatsApp or
e-mail does not know that ID. The message starts another workflow, which knows a phone number or an order. To find
the execution that asked, authors had to save the ID in a table of their own, and call the API of the engine from
inside a workflow.

The input `filter` of `system/wait` was described and never read, so any answer ended the wait.

## Decision Drivers

- An answer reaches the right execution once, on any replica, also when a replica stops on the way.
- It works on MySQL and PostgreSQL with no other service.
- An answer that nobody waits for is easy to see and to handle.

## Considered Options

- Leave the table to the author.
- Events: every message is published, and each workflow says which events it wants.
- A key on the wait, and a step that answers it.

## Decision Outcome

Chosen option: **a key on the wait, and a step that answers it**.

- `system/wait` takes a `key`. It counts inside one environment, and is stored in the row of the wait.
- `system/resume` finds who waits for a key and answers. `POST /v1/awakeables/resolve` does it from outside.
- Of several executions that wait for one key, the one that began last gets the answer: it asked the last question.
  `all` gives it to everyone.
- `filter` is now an expression over `data`. An answer it refuses does not end the wait, by key or by ID.
- The row of a wait says who answered it (`resolved_by`), which is the [key of the step](0106-step-keys.md) or the
  idempotency key of the request. When the step runs again it finds what it did, and answers nobody else.
- An answer for a key that nobody waits for is not kept. The step says so with an edge, or fails with `required` so that its
  retry tries again.
- A wait or a sleep that cannot begin, because its time, key or filter is wrong, fails its step. Before, the execution
  stayed open without end.

### Consequences

- Good: a conversation with a person is two workflows and no table.
- Good: an answer by ID works as before.
- Bad: a filter that was written before and did nothing now counts.
- Bad: two workflows must build the same key. A difference shows only as an answer that finds nobody.
- Bad: an answer that arrives before the wait needs a retry.
- Neutral: AI agents do not get `system/resume` as a tool, because a model could then answer for any execution.

## Pros and Cons of the Options

### Leave the table to the author

- Good: nothing to build.
- Bad: each author has to solve two answers at once, restarts and cancelled executions.

### Events

- Good: an event can come before the wait, and many workflows may read it.
- Bad: someone has to decide how long to keep events that nobody read, and personal messages would stay in them.
- Bad: every message is matched against every wait.

## More Information

- [Wait for an answer](../WAITING-FOR-ANSWERS.md)
- `internal/services/resolve_awakeable.go`, `internal/actors/workflow_resume_step.go`
- Migrations 33 (MySQL) and 44 (PostgreSQL)

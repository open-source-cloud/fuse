# 0057. Failure notices sent by the engine

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

When a workflow fails, nobody knows until someone looks. An error edge can send a message, but it has
to be drawn on every step, and it cannot cover a workflow timeout. How does a workflow tell a person
that it failed?

## Decision Drivers

- One message per failed execution, not one per retry or per replica.
- A notice that fails must not cause another notice.
- A crash between the failure and the message must not lose the notice.
- E-mail, Telegram and WhatsApp already work as packages and should not be written again.

## Considered Options

- **A. A list on the schema, sent by the engine.** `onFailure.notify`, with a server-wide default.
- **B. A failure workflow.** The schema names another workflow to start when it fails.
- **C. Alerts from metrics.** Leave it to Grafana or another monitoring tool.

## Decision Outcome

Chosen option: **A**.

- Each destination names a channel and the inputs of the function that already sends through it. The
  engine calls that function directly. A webhook is the fourth channel.
- `onFailure` replaces the default (`FAILURE_NOTIFY`) instead of adding to it, so an empty list turns
  the notices off.
- The failure is stored with the workflow id as its key, before the final state of the workflow. That
  key is what makes it one notice per execution. The table keeps the error and the state of each
  notice, not the recipients: those are read from the schema when the notice is sent.
- A replica claims a notice with a conditional `UPDATE` that also sets when another one may take it
  over. The same column holds the time of the next attempt. There are 3 attempts.
- Each replica looks for abandoned notices when it starts and every 5 minutes, but not while the engine
  is idle ([ADR-0051](0051-idle-engine-stops-polling-the-database.md)).
- Secrets are resolved before the text of the error is put in, so an error cannot name a secret and
  have it revealed. Values of secrets are removed from the stored delivery error.
- A webhook notice carries a header. The webhook trigger turns it into a mark on the input, and a
  workflow with that mark sends no notice.

### Consequences

- Good: one field covers every way a workflow can fail.
- Good: no second workflow to write, and no loop by construction.
- Bad: delivery is at least once. A replica that dies after sending and before saving sends it again.
- Bad: a second failure after a manual retry is silent.
- Bad: whoever can call an unsigned webhook trigger can add the header and silence that execution.
- Neutral: no digest or limit. A schedule that fails every minute sends a message every minute.

## Pros and Cons of the Options

- **B** is the most flexible, but the failure workflow can fail too and needs its own rule against
  loops. It is still possible: point a webhook notice at a workflow.
- **C** says that something failed, but not which execution and why, and not to the person who owns it.

## More Information

- [Failure notices](../FAILURE-NOTICES.md)
- Event triggers on `workflow.failed` ([ADR-0004](0004-multi-trigger-workflow-initiation.md)) are a separate way to
  react to a failure and are not changed.

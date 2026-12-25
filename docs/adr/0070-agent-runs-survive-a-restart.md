# 0070. Agent runs survive a restart

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

`ai/agent` kept its conversation in memory ([ADR-0047](0047-adk-go-for-models-and-agents.md)). When
the engine stopped, the run was lost, and the workflow stayed in `running` for good: the journal
says that an async step was accepted, and nobody was left to deliver its result. An agent that works
for hours meets a deploy sooner or later. How does it go on from where it was, on any replica,
without sending the same e-mail twice?

## Decision Drivers

- An action with effects is never repeated without knowing it.
- Any replica can continue a run, and two replicas never continue the same one.
- Limits hold over the whole run. A restart does not give an agent a new budget.
- Use what adk-go has. Fuse stores data, it does not get a second agent loop.
- Normalized tables, on MySQL and PostgreSQL.

## Considered Options

- **A. Start the agent again from the beginning.** Simple, but repeats every action.
- **B. Save the adk-go session, and nothing else.** The turns come back, but a call without an answer
  says nothing about whether the tool started.
- **C. Save the adk-go session, and a record of each tool call before it starts.**
- **D. Journal each model answer and tool result as workflow steps**
  ([ADR-0010](0010-durable-execution-journal-and-replay.md)). One log for everything, but the engine
  would have to know the inside of an agent and translate it from and to adk-go.

## Decision Outcome

Chosen option: **C.**

- `internal/agents` implements adk-go's `session.Service` on a small store, with MySQL, PostgreSQL
  and in-memory versions. All of them pass adk-go's own conformance tests. A run's session is keyed
  by workflow id and execution id, and is deleted with the workflow.
- A tool call is saved as `running` before the tool starts and closed with its result after it. When
  a run continues, each call that has no answer in the session falls in one of these cases:

  | Saved as | What happens |
  | --- | --- |
  | not saved | The tool never started, so it runs now. |
  | finished | The saved result is used. |
  | `running`, repeatable tool | It runs again. |
  | `running`, any other tool | It is not run. The model reads that the result is not confirmed. |

- After an unconfirmed call, the same tool with the same arguments is refused for the rest of the
  run, also after another restart.
- A function says that it is **repeatable** in its metadata: running it twice does no more than
  running it once. It is off by default. Fuse sets it on functions that only compute or read, on
  imported API functions that use GET or HEAD, and on MCP tools whose server marks them as read only
  or idempotent.
- Each event has a number in its session, and a write with a number already taken is refused. An
  executor that lost the workflow to another replica stops at its next write, without delivering a
  result.
- `maxIterations`, the new `timeout` and the token count cover the whole run. `timeout` counts
  working time, not the time the engine was down.
- An async function that works inside the engine's process says so with **resumable** in its metadata.
  On recovery the engine runs such a step again with the same execution id, if its result never came.
  This covers all `ai/*` functions, OCR and the timer, which had the same problem. Steps that wait
  for somebody outside, such as an external worker or an approval
  ([ADR-0046](0046-human-approval.md)), are left waiting.

This takes the place of what [ADR-0028](0028-agent-prompt-context-and-memory-model.md) left open
about storing sessions, within one run. Memory across runs builds on the same tables. It also gives
[ADR-0027](0027-async-tool-invocation-sub-execution-channel.md) a base: a run that can stop and
continue does not need a goroutine waiting for a slow tool.

### Consequences

- Good: a run continues on another replica after a crash or a deploy.
- Good: replaying a workflow no longer adds copies of old results to its journal.
- Bad: several small writes per turn. They are short next to a model call.
- Bad: the engine cannot tell whether a cut off action happened. It tells the model, and the workflow
  author has to decide what to do with an answer that says "not confirmed".
- Bad: a model that changes the arguments a little gets past the refusal. Use an idempotency key in
  the tool where a repeat costs money.
- Bad: a chat, a data step or an OCR job that was cut off is paid for again.
- Neutral: session events are stored as bytes in adk-go's encoding. What Fuse itself reads has a
  column. An adk-go upgrade that changes the encoding needs a look at saved sessions.
- Neutral: with the in-memory driver nothing survives, as for the rest of the workflow.
- Neutral: while a deploy runs both versions, a node with the previous version cannot continue an
  agent. The run then waits, as it did before.

## More Information

- Code: `internal/agents`, `internal/packages/functions/ai/agent_run.go`,
  `internal/workflow/workflow.go` (`isCutOff`).
- Guide: [AI-AGENTS.md](../AI-AGENTS.md).
- Related: [ADR-0018](0018-high-availability-and-clustering.md),
  [ADR-0042](0042-agent-tool-credentials-bound-on-the-node.md).

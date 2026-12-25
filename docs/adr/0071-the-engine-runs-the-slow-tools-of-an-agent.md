# 0071. The engine runs the slow tools of an agent

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

An agent could only call functions that answer at once
([ADR-0007](0007-agent-reasoning-loop-and-tools-from-functions.md)). It could not wait a day, ask a
person, or run another workflow. [ADR-0027](0027-async-tool-invocation-sub-execution-channel.md)
proposed a goroutine that waits on a channel, before a run could be saved and continued
([ADR-0070](0070-agent-runs-survive-a-restart.md)). A goroutine does not survive a deploy, and an
approval can take a week. How does an agent use a slow tool?

## Decision Drivers

- Nothing runs while the agent waits, for minutes or for weeks.
- A restart, or a move to another replica, loses no wait and repeats no action.
- Use what exists: adk-go's long-running tools, and Fuse's own sleeps, awakeables, approvals and
  sub-workflows.
- A model never chooses a credential, who approves, or which workflow runs.

## Considered Options

- **A. A waiting goroutine per call** (option A of ADR-0027).
- **B. The agent stops, the engine runs the calls, and the agent starts again when they are done.**
- **C. Each slow call becomes a step of the graph.** The journal would hold steps that no node of the
  schema has, and replay would have to know about agents.

## Decision Outcome

Chosen option: **B.**

- A slow tool is a long-running tool of adk-go. Asking for one saves a wait in `agent_tool_waits`,
  next to the record of the call, and ends the agent's work with the status `waiting`.
- The workflow handler then runs the calls. A call has its own execution id, so its result cannot be
  taken for the agent's. When the last open call has an outcome, the handler starts the agent again
  with the same execution id, and the agent reads the outcomes.
- After a restart the agent's step runs again, finds its calls open and stops again, which makes the
  handler pick them up:

  | Call | After a restart |
  | --- | --- |
  | sleep | Sleeps for the time that is left. |
  | wait for an event | Keeps its awakeable id and deadline. An event that came meanwhile is used. |
  | sub-workflow | The same child. It is started only if it never was. |
  | approval | People are not asked again. An answer that came meanwhile is used. |
  | OCR, reading XML | Runs again. |

- Calls of one turn run in the order the model asked. Once one is waiting, the later ones wait too,
  because "wait for the payment, then send" is often one turn. Only sub-workflows run side by side.
- Slow tools are offered only when the node names them. `schemaId` of a sub-workflow, `approvers` of an
  approval and API keys must be bound on the node ([ADR-0042](0042-agent-tool-credentials-bound-on-the-node.md)).
  A binding may have a name and a description, so several workflows can be offered. Account inputs
  that are not bound are not shown to the model, and are dropped if it writes them anyway.
- Credentials are saved as references and resolved when the call starts.
- Waiting does not count as working time.
- The end of a sub-workflow is announced only on the replica it ran on. The parent also looks at it,
  every 30 seconds at first and every 10 minutes later.
- An agent can start at most 8 levels of workflows below each other, so agents that start agents end.

### Consequences

- Good: a waiting agent costs a few rows. It holds no goroutine, worker or connection.
- Good: replaces the channel of ADR-0027 with less code and no cleanup.
- Good: a tool that runs in an isolated place, answering later, fits the same way.
- Bad: starting the agent again reads its session from the database.
- Bad: two waits that could overlap, such as two approvals in one turn, run one after the other.
- Neutral: `system/foreach` and the timer are not offered. A sleep does what the timer does.
- Neutral: while a deploy runs both versions, a node with the previous version cannot continue a
  waiting agent.

## More Information

- Code: `internal/actors/workflow_agent.go`, `internal/packages/functions/ai/slow_tools.go`,
  `internal/packages/agent_slow_tools.go`.
- How to use it: [AI-AGENTS.md](../AI-AGENTS.md#slow-tools).
- Related: [ADR-0010](0010-durable-execution-journal-and-replay.md),
  [ADR-0026](0026-agent-as-orchestrator-mode.md), [ADR-0046](0046-human-approval.md).

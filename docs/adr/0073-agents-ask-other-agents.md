# 0073. Agents ask other agents

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

One agent with thirty tools and a long prompt works badly. People split the work: one agent talks to the
customer, another knows billing, a third one the law. How do the agents of an engine talk to each other,
when each can take days, run on another replica, and has rules and spending of its own?

## Decision Drivers

- An agent that asks survives a restart, and so does the one that is asked.
- Each agent keeps its own model, tools, limits, trace and version.
- Agents that ask each other must come to an end.
- The author decides who may ask whom, never the model.
- Use adk-go where it does the work.

## Considered Options

- **A. Sub-agents of adk-go inside one node.** The library offers a sub-agent as a tool, or hands the
  conversation over to it.
- **B. Another workflow per agent, asked as a slow tool.**
- **C. A2A between agents of the same engine**, over HTTP.

## Decision Outcome

Chosen option: **B.** In option A all agents share one node: one timeout, one budget, one step in the trace,
and one schema that grows with every agent. An agent wrapped as a tool (`agenttool`) also
works in a session that is only in memory, so a restart would lose what it did, and repeat it. Option C adds a network hop, a key
and polling to reach a workflow the engine can start itself. Agents outside the engine are still asked over
A2A ([ADR-0063](0063-agent2agent-protocol.md)).

- The `agents` input of `ai/agent` lists workflows, each with a description. It must be written in the schema.
- Asking is a long-running tool of adk-go, run by the engine as a sub-workflow
  ([ADR-0071](0071-the-engine-runs-the-slow-tools-of-an-agent.md)).
- The question arrives in the same shape as a message of the chat API or of A2A, so one agent serves people,
  outside agents and the agents next to it.
- The conversation between two agents ([ADR-0072](0072-chat-with-agents.md)) is derived from the one it is
  part of. The second question of a customer finds the billing agent remembering the first.
- An agent cannot ask one that is already waiting above it. It answers with its question instead, and the
  other one asks again with the reply. So agents talk back and forth, but never in a circle.

### Consequences

- Good: the agents can be built, tested, changed and watched one by one.
- Good: no new table and no new protocol.
- Bad: a question costs a workflow execution, some milliseconds and rows more than a call in the same process.
- Bad: the person who chats does not see the answer of the other agent while it is written, only that of the
  agent they talk to.
- Neutral: the sub-agents of adk-go are not used. They fit a hand-over inside one node, if that is needed.

## More Information

- Code: `internal/packages/functions/ai/ask_agents.go`, `internal/actors/workflow_agent.go`,
  `internal/workflow/answer.go`.
- How to use it: [AI-AGENTS.md](../AI-AGENTS.md#agents-that-ask-other-agents).
- Related: [ADR-0026](0026-agent-as-orchestrator-mode.md).

# 0072. Chat with agents

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

An agent answered one task per execution and forgot it
([ADR-0028](0028-agent-prompt-context-and-memory-model.md)). People expect to talk to an agent: to go on
where they stopped, and to see the answer while it is written. How does a conversation fit an engine
that runs workflows, on several replicas, where one answer can wait a week for an approval?

## Decision Drivers

- A conversation goes on for months. An execution has limits, a history and an end.
- The connection of the person, or the replica, can go away at any moment without harm.
- No protocol and no session store of our own.
- What other systems already use, so existing chat interfaces work.

## Considered Options

For the execution:

- **A. One execution per conversation**, which waits for the next message.
- **B. One execution per message. The conversation is a session they share.**

For the protocol:

- **C. An event format of our own.**
- **D. The chat completions format of OpenAI.** It has no place for a tool the agent ran itself, a run
  that goes on after the connection, or a conversation kept by the server.
- **E. AG-UI**, an open protocol between agents and chat interfaces, with a Go library.

## Decision Outcome

Chosen options: **B** and **E**.

**Conversations**

- The `conversation` input of `ai/agent` names a session of adk-go, kept by the store of
  [ADR-0070](0070-agent-runs-survive-a-restart.md). Its owner is the environment and the workflow
  schema, so an id means nothing outside them.
- A run still works in a session of its own. `agent_turns` links it to the conversation, and its events
  are added there when it ends well, in one transaction. So a restart in the middle, a failure, or two
  messages at the same time never leave half a turn in the conversation.
- A run reads the earlier turns that fit in its token budget, newest first, and whole turns only. It is
  told which messages other runs are still working on.
- Conversations have their own retention, `CONVERSATION_RETENTION`. Deleting executions does not cut one
  short.

**The API**

- `POST /v1/chat/{schemaID}` triggers the workflow through the engine's own REST API, with the caller's
  key, as A2A does ([ADR-0063](0063-agent2agent-protocol.md)). The run id is the idempotency key.
- The `chat` block of the schema turns it on. Saving the schema fails if no agent has a conversation.
- The stream reads the store, which every replica has. Pieces of a text that is still being written are
  only passed on inside a replica, and never saved. Following a run later, or from another replica, gives
  the same text.
- A model is asked to stream only when somebody watches.
- Earlier messages in the request are ignored. A caller could otherwise write in the agent's name.
- Tool calls and the reason of a failure are not shown, unless the schema shows the tool calls.

### Consequences

- Good: every message has its own limits, trace and spending.
- Good: a new version of the workflow applies from the next message on.
- Good: an answer that needs an approval can come a week later, and the person can go on talking.
- Bad: on another replica the text appears in whole turns, not piece by piece.
- Bad: each open stream reads the database, from every 100 ms while something happens to every 5 s.
- Bad: a key opens all conversations. Apps keep it on their server and decide who sees which one.
- Neutral: images and tools that run in the caller's browser are left for later.

## More Information

- Code: `internal/chatserver`, `internal/agents/conversation.go`, `internal/agents/live.go`,
  `internal/packages/functions/ai/agent_conversation.go`.
- How to use it: [API.md](../API.md#chat-with-an-agent), [AI-AGENTS.md](../AI-AGENTS.md#conversations).
- Related: [ADR-0056](0056-execution-retention.md), [ADR-0071](0071-the-engine-runs-the-slow-tools-of-an-agent.md).

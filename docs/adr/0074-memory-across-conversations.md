# 0074. Memory across conversations

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Since [ADR-0072](0072-chat-with-agents.md) an agent remembers a conversation. A person who comes back in a
new conversation, or on another channel, is a stranger again. And in a conversation that goes on for a year,
only the latest turns fit in what the model reads. How does an agent remember a person, not only a
conversation?

## Decision Drivers

- Built on the memory of adk-go ([ADR-0047](0047-adk-go-for-models-and-agents.md)).
- One person's data never reaches another, and it can be shown and deleted when the person asks.
- Works on MySQL and PostgreSQL as they are, without an extension or another service.
- Nothing changes for an agent that does not ask for it.

## Considered Options

- **A. Keep the questions and answers, and search them by word.** What the memory services of adk-go do.
- **B. Let the model write notes about the person**, which are always in its prompt.
- **C. Search by meaning**, with embeddings in a vector store.

## Decision Outcome

Chosen option: **A**. B and C can be added later on the same data.

- The `memory` input of `ai/agent` names the person or thing. Like a conversation, the id means nothing
  outside its workflow schema and environment. Without it there is no memory.
- A run that ends well adds its question and its answer to `agent_memories`, one row per message, text only.
  Tool calls and their results are left out: they may hold data the person must not see, and they are out of
  date by the next time.
- A run loads the latest 1000 messages once, and adk-go's in-memory service ranks them. So the search is the
  library's, and both databases give the same result.
- The ten messages that fit the question best are given to the model with it. The model can look for more
  with adk-go's `load_memory`, which runs and is saved like any other tool.
- adk-go's `preload_memory` is not used. It puts the messages in the system prompt, where a sentence
  somebody wrote last month would read as an instruction of the author. Here they are a turn of the user,
  marked as a note.
- Messages the model already reads as part of the conversation are not repeated.
- `GET` and `DELETE /v1/schemas/{schemaID}/memories/{memoryID}` show and delete what is remembered.
  `AGENT_MEMORY_RETENTION` deletes each message at a certain age.

### Consequences

- Good: no second service, and no model call to remember something.
- Good: what the agent remembers are the words that were said, so a person can check them.
- Bad: a word search does not find "refund" when the person wrote "money back". The model can try other
  words with `load_memory`.
- Bad: a run reads up to 1000 rows. Older messages are kept and shown, and not found by the agent.
- Neutral: deleting a conversation or an execution does not delete the memory. An app that removes a person
  has to delete both.

## More Information

- Code: `internal/agents/recall.go`, `internal/packages/functions/ai/agent_memory.go`,
  `internal/handlers/agent_memory.go`.
- How to use it: [AI-AGENTS.md](../AI-AGENTS.md#memory-across-conversations).
- Related: [ADR-0028](0028-agent-prompt-context-and-memory-model.md),
  [ADR-0056](0056-execution-retention.md), [ADR-0070](0070-agent-runs-survive-a-restart.md).

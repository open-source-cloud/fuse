# 0115. Agents find their tools

- Status: Proposed
- Date: 2026-12-27
- Deciders: FUSE maintainers

## Context and Problem Statement

An `ai/agent` node sends the schema of every tool it offers with every model turn. The engine has about 450 functions,
and about 150 of them can be tools without a credential. Their schemas are about 90 KB, which is some 22,000 tokens on
each turn. OpenAI takes at most 128 tools, and models choose worse from a long list.

So an agent gets a short list its author chose, and cannot do what the author did not foresee. How can an agent have
all the tools of the engine?

## Decision Drivers

- A tool the agent does not use costs close to nothing.
- The model calls a tool by its own name and with its own schema, so traces, slow tools and restarts stay as they are.
- It works with every provider.
- What a node already offers does not change.

## Considered Options

- **A. A search tool, and the found tools are offered from the next turn on**
- **B. Two tools: one that searches, and one that calls any function by name**
- **C. The tool search of each provider**

## Decision Outcome

Chosen option: **A**. The input `toolSearch` of the node, off by default, gives the model `tool_find`. Its description
names the packages with how many tools each has. A search returns up to 8 functions that fit the words best, by their
name first and then by what they take and return.

- **All tools are registered, and only the found ones are declared.** A callback takes the others out of each request.
- **What was found is read from the turns of the run**: the answers of `tool_find` and the calls the model made. There
  is nothing new to store, and a restart finds the same.
- **Without `allowedTools`, all functions that can be a tool are searched**, also the ones an agent otherwise gets only by
  name. Those are opt-in because of their number, which no longer matters. `system/wait` still has to be named,
  since nobody would know that the agent waits. Functions that take a credential still need a binding (ADR-0042).
- Bound tools and the tools of MCP servers, other agents and workflows are always offered, because the author named each.

### Consequences

- Good: an agent with every tool starts with a few hundred tokens of schemas.
- Good: together with `workflows` (ADR-0112), its workflows can use every function it could find.
- Bad: finding a tool takes one more turn, and counts for `maxIterations`.
- Bad: new declarations change the start of the request, so a provider's prompt cache starts again after a search.
- Bad: the search compares words and does not know synonyms. The groups in the description help the model to try again.
- Bad: an agent without a list can also do what its author did not think of. A text it reads may try to use that. The
  functions with effects outside that need no credential are few, such as `http/request`, and stay behind the network
  rules of the engine.

## Pros and Cons of the Options

### B. One tool that calls any function

- Good: the declarations never change.
- Bad: the model writes arguments without a schema the provider checks, and every trace and stream names the same tool.
- Bad: slow tools would need a second way to stop the agent.

### C. The search of each provider

- Good: no code of ours for searching.
- Bad: only some providers have one, each in its own way, and adk-go has no common form for it.

## More Information

- Usage: [docs/AI-AGENTS.md](../AI-AGENTS.md#many-tools)
- Code: `internal/packages/functions/ai/find_tools.go`

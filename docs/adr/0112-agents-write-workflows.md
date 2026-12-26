# 0112. Agents write workflows

- Status: Proposed
- Date: 2026-12-26
- Deciders: FUSE maintainers

## Context and Problem Statement

An `ai/agent` node works with the tools its author lists. Work with many items, or that will be repeated, costs one
model turn for each step, and nothing is left of it afterwards. People want to say what they need and have the agent
build it: write a workflow, run it, look at why it failed, correct it and run it again.

A model writes that workflow, and what it reads (a page, an e-mail, a row) may try to steer it. What may such a
workflow do, and who decides?

## Decision Drivers

- A text the agent reads must not gain anything from the agent being able to write workflows.
- Off by default, and turned on by the author of the node.
- A person sees, reads and takes over what the agent wrote, with the screens and the API that exist.
- No second format and no second runtime: an agent's workflow is a workflow.

## Considered Options

- **A. Workflows made only of what the agent already has**
- **B. The whole engine, with an approval before each new workflow runs**
- **C. The tools of the engine's MCP server, given to the agent**

## Decision Outcome

Chosen option: **A**. The input `workflows` of the node, even an empty object, gives the agent eight tools: list the
steps it can use, save, list, read, run and delete workflows, list runs, and read what each step of a run got and gave.

**A workflow gives the agent no new power.** Each step is a function the agent could call itself, so a run is a
sequence of tool calls it could make one by one.

- The steps are the functions in `allowedTools` and `toolBindings`, plus those without effect outside: trigger, `if`,
  `foreach`, `sleep` and the data, statistics and analysis packages. Without `allowedTools` they are the common tools,
  as for the agent itself.
- An input the author bound stays bound. The model writes the name of the binding as the function. The engine puts in
  the function and the bound inputs, as references, and takes them out again when the agent reads the workflow.
- A reference to a secret or a credential in the text of the model is refused, and so is every source but `schema` and
  `flow`.
- The document of the model is decoded into the few fields it may have, and any other field is refused. So it has no
  schedule, webhook, notice, chat or undo, nor whatever the engine gets later.
- These rules are checked when a workflow is saved **and again when it runs**: the node may offer less by then.

**It only runs when the agent runs it.** To give it a schedule or a webhook, a person edits it like any workflow. From
then on it is theirs: the agent wrote a digest of its version in the metadata, and refuses to change, run or delete one
that does not match.

**Limits.** 20 workflows for each owner, 50 nodes and 200 edges, no circles, 10 iterations of a loop at a time,
`maxRuns` runs in one run of the agent (20 by default), `timeout` for each run (10 minutes by default), and the 8 levels
of workflows that start each other.

**Owner.** The id is `agent-<hash>-<name>`. The hash covers the environment, the workflow of the agent and its memory,
or its conversation without one. An agent that serves many people does not show one what it wrote for another. An
agent with neither has one set of workflows for all its runs.

**Running is a slow tool** ([ADR-0071](0071-the-engine-runs-the-slow-tools-of-an-agent.md)): the agent stops, and a restart changes nothing.
A failed run is a result and not an error, because the agent's next step is to read it. `sameInputAs` runs the current
version with the input of an earlier run. Failure notices are off for these workflows: the agent handles the failure.

### Consequences

- Good: a loop over a thousand items is one run and no model turns.
- Good: nothing new to store. Versions, traces, cancelling, turning off and deleting work as they are.
- Bad: scale. An agent that is misled can call a tool it has a thousand times where it could call it a hundred. The
  limits above and a short `allowedTools` are the answer. A tool that must not be called often should not be given.
- Bad: tools of MCP servers, other agents and AI functions cannot be steps yet.
- Bad: an approval the agent is told to ask for is not enforced, neither in its tool calls nor in its workflows.
- Neutral: the workflows stay until the agent or a person deletes them.

## Pros and Cons of the Options

### B. The whole engine, with an approval

- Good: the agent can build anything.
- Bad: a person would have to read a graph and see what it could do with each credential. After a few of them, people
  approve without reading.
- Bad: every correction would wait for a person.

### C. The tools of the MCP server

- Good: it exists.
- Bad: its key covers the whole engine. The agent could change the workflow that limits it.

## More Information

- Usage: [docs/AI-AGENTS.md](../AI-AGENTS.md#agents-that-write-workflows)
- `internal/packages/functions/ai/write_workflows.go` and `workflow_doc.go`, `internal/agentworkflows`
- Later: a schedule or a webhook that the agent asks for and a person approves, AI functions and MCP tools as steps,
  replay from a step, and an age after which unused workflows are deleted.

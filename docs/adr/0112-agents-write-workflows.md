# 0112. Agents write workflows

- Status: Proposed
- Date: 2026-12-26
- Deciders: FUSE maintainers

## Context and Problem Statement

An `ai/agent` node works with the tools its author lists. Work with many items, or that will be repeated, costs one
model turn for each step, and nothing is left of it afterwards. People want to say what they need and have the agent
build it: write a workflow, run it, look at why it failed, correct it and run it again.

A model writes that workflow, and what it reads (a page, an e-mail, a row) may try to steer it. What may such a
workflow do, who decides, and who may let it start by itself?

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
- The document of the model is decoded into the few fields it may have, and any other field is refused. So it cannot
  write a schedule, webhook, notice, chat or undo, nor whatever the engine gets later.
- These rules are checked when a workflow is saved **and again when it runs**: the node may offer less by then.

**It only runs when the agent runs it, until a person says otherwise.** Two ways lead to a schedule or a webhook:

- *The agent asks and a person approves.* With `turnOn` in the input `workflows`, the agent has two more tools:
  `workflow_turn_on` asks for a schedule or a webhook, and `workflow_turn_off` takes it away.
- *A person edits the workflow.* From then on it is theirs: the engine wrote a digest of the version of the agent in the
  metadata, and the agent cannot change, run or delete one that does not match.

**The request is an approval** ([ADR-0046](0046-human-approval.md)), run as a slow tool. The model only says which workflow,
the trigger and why:

- The author writes who is asked and with which account. The model does not see it and cannot choose it.
- The engine writes the question from the saved workflow: when it starts, the next starts, each step and each input.
  Texts of the model are in quotes on one line, so they cannot pass for the engine. Nothing is cut: a workflow that does
  not fit in the question is refused.
- The approval is for that version, by its digest. If the workflow changed before the answer, nothing is turned on. When
  the agent saves a new version of a workflow that is on, that turns it off, and it has to ask again.
- Only the stored answer of a person counts. An API key cannot give it, and neither can a message to the run.
- The model chooses the expression, the timezone and the input of a schedule. `minInterval` (1 hour by default) is the
  shortest time between two starts. A run is skipped while the one before is still going.
- The engine chooses the address of a webhook, from the id of the workflow. Callers need an API key of the engine or, with
  `webhookToken`, the token the author chose. There is no open webhook.
- Runs that start by themselves are in the environment of the agent, and send failure notices again.
- One run of an agent asks at most 5 times.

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
- Bad: a workflow that is on keeps what the node could do when it was approved. Taking a tool away from the node does not
  stop it. A person turns it off, or takes away the credential.
- Bad: what a webhook receives comes from outside, and no agent looks at it before the steps use it. The question says so.
- Neutral: turning off needs no approval, so an agent that is misled can stop a workflow that is on.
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
- `write_workflows.go`, `workflow_doc.go`, `turn_on_workflow.go` and `turn_on_question.go` in
  `internal/packages/functions/ai`, `internal/agentworkflows`, `turnOnWorkflow` in `internal/actors/workflow_agent.go`
- Later: AI functions and MCP tools as steps,
  replay from a step, and an age after which unused workflows are deleted.

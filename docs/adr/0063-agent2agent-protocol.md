# 0063. Agent2Agent: call outside agents, and publish workflows as agents

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

[Agent2Agent](https://a2a-protocol.org) (A2A) is the common protocol for one agent to give work to
another, whatever each is built with. A workflow should be able to call an agent that runs somewhere
else, and other agents should be able to call a workflow. The protocol has its own model (an agent
card, tasks with states, messages, artifacts) that has to meet FUSE's model of executions.

## Decision Drivers

- No protocol code of our own.
- Nothing is published by accident. A published workflow is a new public entry point.
- Works with several replicas, and behind platforms that cut a request after some seconds.
- An execution that takes days, or waits for a person, is still one task.

## Considered Options

For the protocol:

- **A. `a2aproject/a2a-go`, the official Go library, used directly** (chosen).
- **B. The A2A layer of adk-go** (`agent/remoteagent`, `server/adka2a`). It uses the same library, but
  its server runs an adk agent and keeps the task in its own session store. Here a workflow runs, and
  the engine already stores it. Its client is an adk agent, which only an agent node could use.

For the tasks of a published workflow:

- **C. The task is the execution, and nothing else is stored** (chosen).
- **D. A task store of its own.** The library offers one, but it would be a second copy of the state of
  each execution, that can differ from the first after a crash.

## Decision Outcome

Chosen: **A** and **C**.

**Calling.** The package `fuse/pkg/a2a` has `send`, `get-task` and `cancel-task`. `send` asks the agent to
return at once and then checks the task until it ends, so no request stays open for long. The id of the
message is the same each time the same step runs, so an agent that recognizes repeated messages does not
do the work twice when an execution resumes after a restart.

Only public addresses are dialed, plus the networks in `A2A_ALLOWED_PRIVATE_NETWORKS`. The check runs on
the address after name resolution, with the code the SSH packages use (ADR-0043). The token and headers
only go to the host in the `url` input, never to another host named by the agent card or by a redirect.
The `url` cannot come from flow data, because the token goes there.

**Publishing.** A schema has an optional `a2a` block. Without `enabled: true` in it, the workflow is not
served, and the answer is the same as for a workflow that does not exist. `A2A_ENABLED=false` turns the
whole endpoint off. `/a2a/{schemaID}` and its agent card need an API key like the REST API (ADR-0034).

As in the MCP server (ADR-0036), whatever changes something is a call to the REST API in process with
the caller's key, so scopes, validation and idempotency are enforced once. Reads use the repositories.

| Execution | Task |
| --- | --- |
| workflow id | task id |
| untriggered | submitted |
| running, sleeping | working |
| waiting on a node listed in `a2a.questions` | input-required |
| finished, error, cancelled | completed, failed, canceled |
| `contextId` in the trigger input | context id |

A message waits up to `A2A_MAX_WAIT` for the execution to end, and then the caller gets the task as it
is and asks again. The caller only sees executions that were started through A2A for that schema, the
output the schema names, and that a failure happened, not its text. A wait that is not listed in
`questions`, and any human approval, looks like work in progress, so a calling agent cannot answer it.

Protocol versions 1.0 and 0.3 are both served and both called.

### Consequences

- Good: a task survives a restart and is readable from any replica, with no new table.
- Good: long-running agents fit as they are: a sleeping execution is a working task with the same id.
- Bad: no streaming, push notifications or list of tasks. The agent card says so for the first two.
- Bad: the agent card needs a key too, so a public directory of agents cannot read it.
- Bad: an API key with the write scope can call every published workflow, and the REST API. Keys limited
  to one agent need a change to ADR-0034.
- Neutral: `a2a` nodes connect directly, not through `HTTPS_PROXY`, because the address check has to see
  the agent's own address.
- Neutral: the functions are not offered as tools to `ai/agent` nodes yet. They are asynchronous, and tools
  are not (ADR-0027).

# 0116. Accounts of an agent, and a question before it acts

- Status: Proposed
- Date: 2026-12-27
- Deciders: FUSE maintainers

## Context and Problem Statement

An agent with `toolSearch` ([ADR-0115](0115-agents-find-their-tools.md)) finds every function that needs no credential.
The most useful ones need one: e-mail, WhatsApp, Google Drive, cloud storage, a database that takes writes.
`toolBindings` ([ADR-0042](0042-agent-tool-credentials-bound-on-the-node.md)) allows a credential only for a few
functions that were reviewed one by one, and takes one entry for each function, 16 at most.

These functions also change things outside the engine. An agent reads texts that others wrote, and one of them may tell
it to send, delete or pay. How can an agent use the accounts of its author without that risk?

## Decision Drivers

- The model never sees a credential, and cannot choose where one is sent.
- A person can agree to each action, and sees exactly what will run.
- No answer, or an unclear one, means no.
- It survives restarts, and waits for hours without a process.
- What a node already offers does not change.

## Considered Options

- **A. Accounts on the node, and a question the engine asks before a call that acts**
- **B. Only `toolBindings`, with more functions allowed**
- **C. The model asks for approval with a tool**

## Decision Outcome

Chosen option: **A**.

**`accounts`** is a list of `{name, package, bind, functions, description}`. The agent gets every function of the package,
or of a group such as `fuse/pkg/resend`, that works with the inputs the node bound.

- Each package lists the inputs that carry its credential **or decide where it is sent**, such as the host of a mail
  server. The model does not see them, also when the node leaves one out, and arguments it was not shown are dropped.
- Packages that would fall back to the account of the engine itself need their credential bound.
- Some functions are never offered: the ones that hand out keys or move webhooks, and `ssh/exec`
  ([ADR-0044](0044-remote-commands-over-ssh.md)).
- Files that a function saves go to `agent-files/<workflow id>/`, so a model cannot replace a file others rely on.
- The credential is resolved by the engine, passed as a secret value and removed from what goes back to the model.

**`confirm`** makes the agent stop before a call that acts. The question is a wait like the ones of slow tools
([ADR-0071](0071-the-engine-runs-the-slow-tools-of-an-agent.md)): an awakeable that shows the tool and its arguments. The call runs only
after somebody resolved it with `approved: true`. Otherwise the model reads why it did not run.

- Whether a call acts is a property of the function, not a judgement of the model. A function nobody listed as reading
  counts as one that acts, and so do imported functions, workers and tools of MCP servers that do not say that they
  can be repeated. HTTP requests act unless their method is GET or HEAD.
- Questions come one at a time, in the order the model asked.
- A run of a workflow that the agent wrote is one question, which lists its steps that act. The answer covers the
  workflow as it was when the question was asked.

### Consequences

- Good: an agent can use all accounts of its author, and a text it reads cannot make it send anything by itself.
- Good: no new table. The questions are waits and awakeables.
- Bad: with `confirm`, a job without a person nearby stops for up to 24 hours at its first action.
- Bad: reading is never asked about. An agent that reads one account and may call an address with GET could carry what
  it read out in that address. The network rules of the engine are the limit there.
- Bad: `confirm` is off by default, because existing nodes run without a person. An author who offers an account
  should turn it on.
- Bad: a workflow that an agent wrote and a person turned on runs later without a question.
- Bad: each package has to say which of its functions only read. A test fails when the list names one that does not exist.

## Pros and Cons of the Options

### B. More functions in `toolBindings`

- Good: nothing new to learn.
- Bad: an entry for each function. The Resend package alone has about 90.
- Bad: nothing stops a call that acts.

### C. The model asks with a tool

- Good: exists already, as `fuse/pkg/approval/request`.
- Bad: the model decides whether to ask and what to show, so it can be talked out of it.

## More Information

- Usage: [docs/AI-AGENTS.md](../AI-AGENTS.md#accounts)
- Code: `internal/packages/agent_accounts.go`, `internal/packages/functions/ai/accounts.go` and `confirm.go`

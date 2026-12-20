# 0042. Agent tool credentials bound on the node

- Status: Proposed
- Date: 2026-12-20
- Deciders: Gustavo Bertoi

## Context and Problem Statement

`ai/agent` offers FUSE functions as tools ([ADR-0007](0007-agent-reasoning-loop-and-tools-from-functions.md)).
Functions that take a credential as input (`sql/query` with its `dsn`, `mcp/call` with its
server URL and token, the cloud, email, Telegram and WhatsApp packages) are denied as tools: the
model would have to write the credential, and the LLM provider would see it. That left no safe
way for an agent to answer questions from a database (#159) or to use the tools of an MCP server
(#157).

## Decision Drivers

- A model never writes, chooses or reads a credential.
- The schema author, not the model, decides which database or server an agent can reach.
- Credentials resolve per environment, like every other reference ([ADR-0031](0031-settings-secrets-and-environments.md)).
- Functions that write to a customer system (`sql/exec`) stay out of reach.

## Considered Options

- Resolve credential references in the arguments the model writes.
- Resolve references nested inside node inputs in the engine (maps and lists), so a binding list
  arrives at the agent already resolved.
- Let the agent node bind inputs to values the schema author wrote, and resolve the references in
  those values itself through a narrow resolver.

## Decision Outcome

Chosen option: **bind inputs on the node**. The agent gets an `ai.RefResolver` (secret store,
scoped to the workflow environment) and uses it only for config the schema author wrote:

- `toolBindings`: `{function, bind}` entries. Bound inputs are removed from the tool schema the
  model sees, merged over the model's arguments when the tool runs (the model cannot override
  them), passed as `SecretValue` so sinks redact them, and scrubbed (value and connection
  string password) from tool errors and results before they go back to the model.
- `mcpServers`: `{name, credential, tools, timeout}` entries. The credential's `url` and `token`
  fields reach the MCP client only.

A function is bindable when it is an ordinary tool, or when it is listed in `bindableTools` with
the inputs that must be bound (today `sql/query` needs `dsn`). `sql/exec` and functions not in
that list stay denied.

### Consequences

- Good: agents can query a database and use MCP servers without the model or the provider seeing
  a credential.
- Good: adding another credential-taking function is one line in `bindableTools`, after a review
  of what it can do.
- Bad: the model still sees the data the tool returns; a read-only, least-privilege database user
  remains the real limit.
- Neutral: references inside other nested node inputs are still not resolved by the engine.

## More Information

Issues #157 and #159. Code: `internal/packages/functions/ai/tool_bindings.go`,
`internal/packages/functions/ai/mcp_tools.go`, `internal/packages/agent_tools.go`.

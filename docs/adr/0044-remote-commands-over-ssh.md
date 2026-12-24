# 0044. Remote commands over SSH, off by default

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

`ssh/exec` runs a shell command on a server. No other function can do as much damage: a mistake in
a schema, a value from a webhook or a model's answer could become a command on a production
machine. Under which limits does the engine offer it?

## Decision Drivers

- An engine that does not need remote commands must not have them.
- Run-time data must never become part of a command.
- A model must not choose what runs.

## Considered Options

- Leave it out, and let teams write a package worker ([ADR-0037](0037-package-workers-over-http.md)).
- Offer it to every workflow, relying on the credential to limit it.
- Offer it only for servers the operator lists, with a fixed command.

## Decision Outcome

Chosen option: **only for servers the operator lists, with a fixed command**, on top of the
connection rules of [ADR-0043](0043-outgoing-ssh-connections.md):

- `SSH_EXEC_ALLOWED_HOSTS` is empty by default, and then every command is refused. The same
  variable turns the package on and names the servers, so there is no "on for every server" by
  accident. `*` says it on purpose.
- `command` must be text written in the schema. This is checked when the schema is saved, as for
  the SQL text of `sql/query`. Values go in `args`, each quoted as one word for a POSIX shell.
- Secrets are refused in `args`, because they would show in the server's process list.
- Time and output have limits the operator sets.
- Each command leaves a log line with the workflow, server, user and exit code.
- It is not an agent tool and not in `bindableTools`.

### Consequences

- Good: with the default settings nothing changes for existing engines.
- Good: data from a trigger or a model can be an argument but not a command.
- Bad: whoever can save schemas on an engine where it is on can run any command on the listed
  servers. That includes AI clients of the engine's MCP server
  ([ADR-0036](0036-mcp-server-over-the-http-api.md)). The server's own user permissions remain the
  real limit.
- Bad: the quoting only covers POSIX shells, not Windows.
- Neutral: when the time limit passes the engine cannot make sure the remote process stopped.

## More Information

Code: `internal/packages/functions/ssh`, `internal/workflow/static_inputs.go`. Usage:
`docs/packages/ssh.md`.

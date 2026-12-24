# 0043. Rules for outgoing SSH connections

- Status: Proposed
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

The `sftp` package connects to servers over SSH with a password or a private key. Other packages
that need SSH will do the same. An SSH client has choices that are easy to get wrong: accepting any
host key, taking a key from a schema in clear text, or connecting to a server on the engine's own
network because a workflow named it. Which rules does every SSH connection follow?

## Decision Drivers

- A credential must only reach the server the schema author meant.
- A workflow must not be a way into the engine's private network.
- Packages must not each write their own version of these rules.

## Considered Options

- Accept the host key on first use and remember it.
- Make host key checks optional, with an "insecure" input.
- Require the expected host key on the node.

## Decision Outcome

Chosen option: **require the expected host key on the node**, in one package
(`internal/packages/sshconn`) that opens every connection:

- `hostKey` is required, as a public key or a SHA256 fingerprint. There is no input or setting that
  skips the check.
- `password`, `privateKey` and `passphrase` are accepted only as values resolved from the secret
  store ([ADR-0031](0031-settings-secrets-and-environments.md)). This is checked when the schema is
  saved and when the node runs.
- `host`, `port`, `username` and `hostKey` cannot be mapped from flow data.
- The address is checked after name resolution, on the socket being opened. Only public addresses
  pass, by the same test the browser worker uses, plus the networks the operator lists in
  `SSH_ALLOWED_PRIVATE_NETWORKS`.
- Every call has a time limit, and the connection closes when it ends.
- Functions that use it are not agent tools and are not in `bindableTools`
  ([ADR-0042](0042-agent-tool-credentials-bound-on-the-node.md)).

Remembering the key on first use was rejected because the first connection is as exposed as any
other, and every environment and restart without shared storage would be a first use.

### Consequences

- Good: a server that was replaced or impersonated fails the node instead of receiving the
  credential.
- Good: reaching a private server is a decision of the operator, not of the schema author.
- Bad: setting up a node takes one more step, and a node must be edited when the server changes its
  host key.
- Bad: a workflow that picks one of many servers at run time needs one node per server.
- Neutral: hosts that only offer SHA-1 signatures or other algorithms the Go library turns off
  cannot be reached.

## More Information

Code: `internal/packages/sshconn`, `internal/packages/functions/sftp`,
`internal/workflow/static_inputs.go`. Usage: `docs/packages/sftp.md`.

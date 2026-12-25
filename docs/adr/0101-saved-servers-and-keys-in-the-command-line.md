# 0101. Saved servers and their keys in the command line

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

People work with more than one engine: one on their computer, and others that are shared. Every command needed
the address and the API key again. Where does the command line keep them?

## Decision Drivers

- An API key can start and change workflows, so it is a password.
- The same commands must work in scripts and CI, where nobody answers a question.
- It must be hard to change the wrong engine by mistake.

## Considered Options

- A JSON file for the list, and the keychain of the system for the keys.
- Everything in the JSON file.
- Only variables, as before.

## Decision Outcome

**A JSON file and the system keychain.**

- `~/.config/fuse/config.json` has the names, the addresses and which one is current. The mode is `0600`.
- A key goes to the keychain of macOS, Windows or the Linux desktop. Without one, as in a container, it goes
  to the file, and the command says so.
- A key is stored under the name and the address of its server. Another address never gets it.
- The order is `--server`, `FUSE_SERVER`, the current server and then the engine on this computer.
  `FUSE_API_KEY` wins over a saved key. CI uses the variables and saves nothing.
- No option takes a key, because it would stay in the history of the shell.
- Commands that publish name the server they use.
- `fuse dev` is an engine that never reads the database, bucket or cluster of the environment, so trying
  something cannot change real data.
- AI agents start `fuse mcp serve <server>`, which passes the MCP tools of the engine on and adds the key. So
  the key is not copied to the settings of each agent.
- `fuse mcp install` uses the own command of the agent when it has one. It shows each change and asks first.

### Consequences

- Good: a second engine is one word in a command.
- Good: a copy of the file, in a backup for example, has no keys on most computers.
- Good: a new key is saved once, and every agent uses it.
- Bad: the agent needs `fuse` on the computer. One that runs elsewhere connects to `/mcp` with a key.
- Bad: two more dependencies, `go-keyring` and `golang.org/x/term`.
- Bad: with a current server, a command without `--server` can reach production. It names the server for that
  reason.

## Pros and Cons of the Options

- **Everything in the file**: simplest, but every program of the user can read the keys.
- **Only variables**: nothing to store, but people write keys in their shell files.

## More Information

Code: `internal/cliconfig` and `internal/app/cli/target.go`. Guide: [Command line](../CLI.md).

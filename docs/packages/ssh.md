# SSH

Package id: `fuse/pkg/ssh`

Runs a command on a server over SSH and returns its output and exit code. To move files, use the
[SFTP package](sftp.md).

## Turning it on

The package is off by default. The operator turns it on by listing the servers workflows may run
commands on:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SSH_EXEC_ALLOWED_HOSTS` | empty (off) | Comma separated servers, as `host` or `host:port`, exactly as nodes write them. `*` allows any |
| `SSH_EXEC_MAX_TIMEOUT` | `10m` | Longest time limit a node may ask for |
| `SSH_EXEC_MAX_OUTPUT_BYTES` | `262144` | How much of stdout, and of stderr, is kept |
| `SSH_ALLOWED_PRIVATE_NETWORKS` | empty | Private networks nodes may connect to, see [Network](sftp.md#network) |

A private server needs both: its name in `SSH_EXEC_ALLOWED_HOSTS` and its network in
`SSH_ALLOWED_PRIVATE_NETWORKS`.

Anyone who can save a schema, including an AI client connected to the engine's MCP server, can
write a workflow that runs commands on the listed servers with the credentials stored in the
engine. List only servers where that is acceptable, and sign in with a user that can do only what
the workflow needs. A `command="..."` entry in the server's `authorized_keys` limits a key to one
command.

## exec

The connection inputs (`host`, `port`, `username`, `hostKey`, `password`, `privateKey`,
`passphrase`) and their rules are in [Connection](sftp.md#connection).

| Input | Meaning |
| --- | --- |
| `command` | The command. It must be written in the schema, without references to flow data, secrets or credentials |
| `args` | List of values added after the command, each one quoted |
| `stdin`, or `stdinFile` (object store key) | What the command reads from its standard input |
| `allowFailure` | Succeed even when the exit code is not 0 (default false) |
| `timeout` | Seconds for the whole call (default 60) |

Output: `exitCode`, `stdout`, `stderr`, `truncated` (true when either was cut) and `durationMs`.

```json
[
  {"source": "schema", "value": "app.example.com", "mapTo": "host"},
  {"source": "schema", "value": "deploy", "mapTo": "username"},
  {"source": "schema", "value": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...", "mapTo": "hostKey"},
  {"source": "credential", "variable": "app-server.privateKey", "mapTo": "privateKey"},
  {"source": "schema", "value": "/opt/app/bin/reindex --", "mapTo": "command"},
  {"source": "flow", "variable": "previous.ids", "mapTo": "args"}
]
```

- `args` are quoted for a POSIX shell (`sh`, `bash`, `zsh`), so a value cannot start another
  command. The quoting does not hold for `cmd.exe` or PowerShell: do not pass run-time data to a
  Windows server. A value that starts with `-` can still be read as an option by the program, so
  end the command with `--` when it supports it.
- Send secrets in `stdin`. They are refused in `args`, because command lines show in the server's
  process list.
- An exit code other than 0 fails the node. The result still has `exitCode`, `stdout` and `stderr`.
- When the time limit passes, the connection closes and the node fails. The command may keep
  running on the server, so think about this before giving the node a retry policy.
- The output is stored with the run, like that of any node. Do not print secrets.
- There is no terminal, so commands that need one (`sudo` asking for a password, editors) fail.

The engine logs the workflow, server, user and exit code of every command that got past the
checks, and not the command or its output.

## AI agents

`exec` is not offered to `ai/agent` as a tool, and cannot be bound to one with `toolBindings`.

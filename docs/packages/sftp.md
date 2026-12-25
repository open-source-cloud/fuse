# SFTP

Package id: `fuse/pkg/sftp`

Lists, reads, writes, moves and deletes files on an SFTP server, such as the ones banks,
accountants and suppliers use to exchange files.

Files move through the engine object store by key, as in the other packages (see
[Files](sheet.md#files)). `sftp/get` with `file` followed by `sheet/csv-read` reads a CSV from the
server without the data passing through the node payloads.

## Connection

Every function takes these inputs:

| Input | Meaning |
| --- | --- |
| `host`, `port` (22), `username` | The server and the user |
| `hostKey` | The server's public host key, or its SHA256 fingerprint. Required |
| `password`, or `privateKey` with an optional `passphrase` | How to sign in. With both, the key is tried first |
| `timeout` | Seconds for the whole call (default 120, max 900) |

```json
[
  {"source": "schema", "value": "sftp.example.com", "mapTo": "host"},
  {"source": "schema", "value": "acme", "mapTo": "username"},
  {"source": "schema", "value": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...", "mapTo": "hostKey"},
  {"source": "credential", "variable": "bank-sftp.privateKey", "mapTo": "privateKey"}
]
```

### Host key

A node must say which host key it expects, so nobody between the engine and the server can read
the password or the files. Get the key with:

```sh
ssh-keyscan -t ed25519 sftp.example.com
```

`ssh-keyscan` trusts whatever answers, so compare its fingerprint (`ssh-keygen -lf -`) with the one
the server's owner gives you. `hostKey` takes the whole line, only the key, or a fingerprint
(`SHA256:...`), one per line when there are several. Prefer the key: a server with keys of several
kinds shows the kind the node lists, while with a fingerprint it may show another one. When the
key does not match, the error names the kind and the fingerprint the server showed.

### Credentials

`password`, `privateKey` and `passphrase` only accept values from a credential or a secret. A
literal or a value from another node is refused when the schema is saved, and again when the node
runs. `host`, `port`, `username` and `hostKey` cannot come from another node either, since that
would let run-time data choose where the credential is sent.

### Network

Only public addresses are allowed. The check is on the address the name resolves to, at the moment
of the connection. To reach a server on your own network, list the network:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SSH_ALLOWED_PRIVATE_NETWORKS` | empty | Comma separated networks in CIDR form that nodes may connect to, for example `10.20.0.0/16,192.168.1.10/32` |

## Functions

| Function | Inputs | Output |
| --- | --- | --- |
| `list` | `path` (a folder), `pattern` (for example `*.xml`), `limit` (default 1000) | `entries` (`name`, `path`, `type`, `size`, `modified`), `count`, `truncated` |
| `get` | `path`, `file` | `file` (object store key it was saved to) or `content` / `contentBase64` (up to 1 MiB), `name`, `contentType`, `size` |
| `put` | `path`, `file` or `content` or `contentBase64`, `createDirs`, `overwrite` | `path`, `size` |
| `move` | `path`, `to`, `createDirs`, `overwrite` | `path` |
| `delete` | `path` (a file) | `path` |

`type` is `file`, `dir` or `other` (links, pipes, devices). `list` does not go into subfolders.

`put` and `move` refuse to replace a file unless `overwrite` is true. `move` with `overwrite` needs
the `posix-rename@openssh.com` extension, which OpenSSH has. `delete` refuses folders.

A `put` writes straight to `path`, so a program watching the folder can see the file before it is
complete, and a failed upload can leave part of it there. When that matters, upload to a temporary
name and `move` it.

Files are read and written up to 100 MiB.

## AI agents

No sftp function is offered to `ai/agent` as a tool, and none can be bound to one with
`toolBindings`. Use them as workflow nodes.

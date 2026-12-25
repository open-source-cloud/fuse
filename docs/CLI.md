# Command line

`fuse` is one program. It runs the engine, and it has commands to check and run a workflow file, prepare
the database and manage keys and secrets. [Install it](INSTALL.md) with one command, or use the Docker
image.

| Command | What it does | Needs |
| --- | --- | --- |
| [`fuse server`](#fuse-server) | Starts the engine | |
| [`fuse health`](#fuse-health) | Asks a running engine on this machine if it is up | A running engine |
| [`fuse workflow validate`](#fuse-workflow-validate) | Checks workflow files without saving them | |
| [`fuse workflow`](#fuse-workflow) | Runs a workflow file once and prints the result | |
| [`fuse mermaid`](#fuse-mermaid) | Draws a workflow file as a Mermaid flowchart | |
| [`fuse migrate`](#fuse-migrate) | Applies the database migrations | A database |
| [`fuse seed examples`](#fuse-seed-examples) | Saves the workflow files of a folder | A database and an object store |
| [`fuse api-keys`](#fuse-api-keys) | Creates, lists and revokes API keys | A database |
| [`fuse secrets`](#fuse-secrets) | Sets, lists and deletes secrets | A database |
| [`fuse credentials`](#fuse-credentials) | Sets, lists and deletes credentials | A database |
| [`fuse completion`](#fuse-completion) | Prints the completion script of your shell | |

`fuse --help` lists the commands, and `fuse <command> --help` the options of one.
`fuse --version` says which version you have.

## Run it with Docker

The program is `/fuse` in the image. The image starts the server, and any other command goes after its
name:

```bash
docker run --rm -p 9090:9090 uranustechnologies/fuse
docker run --rm uranustechnologies/fuse /fuse --help
```

A command that reads a file needs the folder of the file in the container:

```bash
docker run --rm -v "$PWD:/work" -w /work uranustechnologies/fuse /fuse workflow validate order.json
```

A command that uses the database needs the same variables as the server. In a container that already
runs, they are there:

```bash
docker exec my-fuse /fuse -l warn api-keys list
```

## Options of every command

| Option | Default | What it does |
| --- | --- | --- |
| `-l`, `--loglevel` | `LOG_LEVEL`, or `info` | `debug`, `info`, `warn` or `error` |
| `--log-format` | `LOG_FORMAT`, or `json` | `json`, or `console` to read it in a terminal |
| `-p`, `--port` | `PORT`, or `9090` | The port of the HTTP API |
| `-o`, `--observer` | off | Starts the observer of the actors with the engine |
| `--no-color` | off | No colors in the output |

An option wins over its variable. The other settings are only variables: see
[Deployment](DEPLOYMENT.md).

The commands also write log lines. Add `-l warn` to see only the result. A command that fails exits with
a code other than 0.

## fuse server

Starts the engine and its HTTP API. Without `DB_DRIVER` it keeps everything in memory, and a restart
loses it.

```bash
fuse server --log-format console
```

With a database, the workflow files go to an object store, which can be a folder:

```bash
export DB_DRIVER=mysql DB_MYSQL_DSN='fuse:password@tcp(localhost:3306)/fuse'
export OBJECT_STORE_DRIVER=filesystem OBJECT_STORE_FS_BASE_PATH=./data
fuse server
```

## fuse health

Asks `/health` of the engine on this machine, for a container health check. It prints `OK`, or fails.

```bash
fuse health -p 9090
```

## fuse workflow validate

Checks one or more workflow files. It prints each problem with its place, and saves and runs nothing.

```console
$ fuse workflow validate order.json invoice.json
order.json: ok
invoice.json:
  error: nodes[1].function (sum): function "fuse/pkg/logic/summ": loaded function not found [unknown_function]
Error: 1 of 2 workflow files failed
```

| Option | What it does |
| --- | --- |
| `--strict` | Fails on warnings too |
| `--server` | Asks a running engine, which also knows its own packages and saved workflows |

Without `--server` it works offline, with the built-in packages. With it, the API key comes from
`FUSE_API_KEY`:

```bash
FUSE_API_KEY=fuse_... fuse workflow validate --server https://fuse.example.com order.json
```

What it checks is in the [HTTP API](API.md).

## fuse workflow

Starts an engine, runs the file once, prints the result of the run and stops. It fails when the workflow
does not finish, or when it takes more than 5 minutes.

```bash
fuse -l warn workflow -c order.json
```

| Option | What it does |
| --- | --- |
| `-c`, `--config` | The workflow file |
| `-e`, `--environment` | The environment of its secrets. The default is `FUSE_ENVIRONMENT` |

- The workflow starts without an input.
- Everything stays in memory, unless `DB_DRIVER` is set. Then the workflow is saved in that database.
- It uses the port of the engine, so choose another one when a server runs on the machine: `-p 9191`.
- It does not work with `API_AUTH_ENABLED=true`.

## fuse mermaid

Prints a workflow file as a [Mermaid](https://mermaid.js.org) flowchart, which GitHub and other tools
draw.

```bash
fuse mermaid -c order.json > order.mmd
```

## fuse migrate

Applies the migrations that the database does not have yet, and stops. The server does the same when it
starts, so use this command to do it before a deploy.

```bash
DB_DRIVER=mysql DB_MYSQL_DSN='fuse:password@tcp(localhost:3306)/fuse' fuse migrate
DB_DRIVER=postgres DB_POSTGRES_DSN='postgres://fuse:password@localhost:5432/fuse' fuse migrate
```

It has no command to go back. Back up the database first.

## fuse seed examples

Saves each `.json` file of a folder as a workflow. A workflow with the same ID gets a new version.

```bash
fuse seed examples --dir ./workflows
```

| Option | Default | What it does |
| --- | --- | --- |
| `--dir` | `examples/workflows` | The folder. Its subfolders are not read |
| `--ci` | off | Skips the examples that need a timer, an AI model or another service |
| `--continue-on-error` | off | Goes on after a file that fails. The command still fails at the end |

It needs the database and the object store of the server, with the same `DB_*` and `OBJECT_STORE_*`
variables. With the memory object store, the workflows are gone when the command ends.

## fuse api-keys

Manages the keys of the [HTTP API](API.md), which the server asks for with `API_AUTH_ENABLED=true`.
It needs `DB_DRIVER`. With the memory driver, use `API_AUTH_ADMIN_KEY` and the API.

```console
$ fuse -l warn api-keys create ci --scopes read,write --expires-in 720h
id:     7b1002be6f6f
name:   ci
scopes: read,write
key:    fuse_7b1002be6f6f_...

Store the key now: it cannot be shown again.
```

| Command | What it does |
| --- | --- |
| `fuse api-keys create <name>` | Creates a key and shows it once |
| `fuse api-keys list` | Lists the keys, without their secret part |
| `fuse api-keys revoke <id>` | Revokes a key. It stays in the list as `inactive` |

| Option of `create` | Default | What it does |
| --- | --- | --- |
| `--scopes` | `read` | `read`, `write`, `admin` and `worker`, with commas |
| `--packages` | | The packages whose steps a key with the scope `worker` may take, with commas ([Workers](WORKERS.md)) |
| `--expires-in` | `0`, never | How long the key works, in hours: `720h` is 30 days |

## fuse secrets

Manages the secrets that workflows read by name. It needs `SECRETS_DRIVER=postgres` or `mysql`, with the
database and `SECRETS_ENCRYPTION_KEY` of the server. A secret of Vault or of a cloud is changed there.

```bash
fuse secrets set PAYMENTS_KEY 'the value'
fuse secrets list
fuse secrets delete PAYMENTS_KEY
```

`list` shows names, never values. `--env` chooses the environment, and the default is
`FUSE_ENVIRONMENT`. The value stays in the history of your shell. To avoid that, read it from a file:
`fuse secrets set PAYMENTS_KEY "$(cat key.txt)"`.

## fuse credentials

Manages credentials: a group of secret fields under one ID, such as the user and the password of a
database. It needs the same settings as `fuse secrets`. Each `set` writes one field.

```bash
fuse credentials set shop-db user shop --type mysql
fuse credentials set shop-db password 'the value' --type mysql
fuse credentials list
fuse credentials delete shop-db
```

`--type` is a name of your choice. Repeat it in each `set`, because without it the type becomes
`custom`. `--env` works as in `fuse secrets`, and `list` shows the names of the fields, never values.

## fuse completion

Prints a script that completes the commands in `bash`, `zsh`, `fish` or `powershell`:

```bash
source <(fuse completion zsh)
```

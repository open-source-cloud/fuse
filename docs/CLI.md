# Command line

`fuse` is one program. It runs the engine, works with engines that run elsewhere, checks and publishes
workflow files, prepares the database and manages keys and secrets. [Install it](INSTALL.md) with one
command, or use the Docker image.

| Command | What it does | Needs |
| --- | --- | --- |
| [`fuse dev`](#fuse-dev) | Starts an engine in memory, to try things | |
| [`fuse servers`](#fuse-servers) | Saves the engines you use and picks the current one | |
| [`fuse doctor`](#fuse-doctor) | Says why an engine does not answer and how to fix it | |
| [`fuse run`](#fuse-run) | Runs a saved workflow and follows it | A running engine |
| [`fuse runs`](#fuse-runs) | Lists runs, and shows, cancels or repeats one | A running engine |
| [`fuse ui`](#fuse-ui) | Shows runs, workflows and servers on a screen in the terminal | A running engine |
| [`fuse workflow list`](#fuse-workflow-list) | Lists the saved workflows | A running engine |
| [`fuse mcp`](#fuse-mcp) | Connects Claude Code and other AI agents to an engine | A running engine |
| [`fuse diff`](#fuse-diff-and-fuse-apply) | Shows what a publish would change | A running engine |
| [`fuse apply`](#fuse-diff-and-fuse-apply) | Publishes a folder of workflow files | A running engine |
| [`fuse server`](#fuse-server) | Starts the engine | |
| [`fuse health`](#fuse-health) | Asks a running engine on this machine if it is up | A running engine |
| [`fuse workflow validate`](#fuse-workflow-validate) | Checks workflow files without saving them | |
| [`fuse workflow`](#fuse-workflow) | Runs a workflow file once and prints the result | |
| [`fuse mermaid`](#fuse-mermaid) | Draws a workflow file as a Mermaid flowchart | |
| [`fuse media-worker`](#fuse-media-worker) | Makes the videos of an engine on another machine | FFmpeg and an object store |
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

The commands that use the database also write log lines. Add `-l warn` to see only the result.

| Exit code | Meaning |
| --- | --- |
| `0` | It worked |
| `1` | It failed |
| `2` | A wrong option, argument or server name |
| `3` | The engine does not answer, or it refuses the API key |
| `4` | `fuse run` or `fuse runs follow`: the run failed or was cancelled |

## fuse dev

Starts an engine to try things out. It keeps everything in memory and answers only on this computer,
without an API key.

```console
$ fuse dev ./workflows
saved daily-report
Fuse is running on http://localhost:9090, in memory
  API docs  http://localhost:9090/docs
  MCP       http://localhost:9090/mcp
Stop it with Ctrl+C. Everything in it is then gone.
```

- With a folder, it saves the `.json` workflow files in it and in its subfolders first.
- It uses no database, bucket, cluster or secret manager, also when `DB_*` and similar variables are set.
  `LLM_*` and `FUSE_SECRET_*` work as in the server.
- The other commands reach it as the server `local`. On another port, `fuse dev -p 9191`, save it first:
  `fuse servers add dev http://localhost:9191`.

## fuse servers

Saves the address and the API key of the engines you use, so you do not repeat them.

```console
$ fuse servers add production https://fuse.example.com
API key (empty for none):
Saved production (https://fuse.example.com). The key is in the system keychain.
It is the current server.
$ fuse servers
   NAME        ADDRESS                   KEY
*  production  https://fuse.example.com  in the keychain
   local       http://localhost:9090     none
```

| Command | What it does |
| --- | --- |
| `fuse servers` | Lists them, with `--json` for scripts. It never shows a key |
| `fuse servers add <name> <address>` | Saves an engine, or changes a saved one. It calls the engine first |
| `fuse servers use <name>` | Makes one the current server |
| `fuse servers remove <name>` | Forgets one and its key. The key works until you revoke it |

| Option of `add` | What it does |
| --- | --- |
| `--key-stdin` | Reads the key from the standard input, for scripts |
| `--no-key` | Saves without a key and does not ask |
| `--key-in-file` | Keeps the key in the file, not in the system keychain |
| `--no-check` | Saves without calling the engine |
| `--use` | Makes it the current server |

A command that calls an engine picks the first of these:

1. The option `--server`, with a saved name or an address.
2. The variable `FUSE_SERVER`, the same way.
3. The current server.
4. `local`, which is always `http://localhost:9090`.

Its key is `FUSE_API_KEY` when it is set, and otherwise the one saved with that server. A CI job needs no
saved server: set `FUSE_SERVER` and `FUSE_API_KEY`.

The list is a JSON file, `~/.config/fuse/config.json`, or the path in `FUSE_CONFIG`. The keys go to the
keychain of macOS, the credential manager of Windows or the secret service of a Linux desktop. Where there is
none, the key goes to the file, which only your user can read.

## fuse doctor

Checks the saved servers, the engine, the API key and what it may do, and MCP. Each problem comes with what
to do. It changes nothing.

```console
$ fuse doctor
ok       Saved servers: 1 in /home/ana/.config/fuse/config.json
ok       Server: production (https://fuse.example.com)
ok       Engine: answered in 182ms
warning  API key: accepted, from the keychain. It can only read
         To run and publish workflows, use a key with the write scope
ok       Readiness: the engine takes work
ok       MCP: AI agents can connect at https://fuse.example.com/mcp. For Claude Code: fuse mcp install claude
```

`--server` checks another server and `--json` prints the checks for a script. It fails when a check fails,
and not because of a warning.

## fuse run

Starts a workflow that is saved on the engine, prints each step when it ends and then the result.

```console
$ fuse run send-invoice --input '{"order": 42}'
server: production (https://fuse.example.com)
run 01a2abb2-705b-7ea9-a59f-82f476748bc1
  ok       read-order  120ms
  ok       send-email  1.4s
finished in 1.5s
{
  "sent": true
}
```

| Option | What it does |
| --- | --- |
| `-i`, `--input` | The input: a JSON object, `@order.json` for a file, or `-` for the standard input |
| `-e`, `--environment` | The environment of its secrets |
| `-d`, `--detach` | Starts it and does not wait |
| `--idempotency-key` | Running again with the same key gives the first run back |
| `--json` | Prints the result with its id and status as JSON |

Only the result goes to the standard output, so `fuse run daily-report > report.json` works. Ctrl+C stops
following, and the run goes on. To run a file that is not saved anywhere, use [`fuse workflow`](#fuse-workflow).

## fuse runs

```bash
fuse runs                                     # the latest 20
fuse runs --workflow send-invoice --status error
fuse runs show                                # the last run you started
fuse runs show 01a2abb2-705b-7ea9-a59f-82f476748bc1 --full
```

| Command | What it does |
| --- | --- |
| `fuse runs` | Lists runs. `--workflow` and `--status` filter, `--limit` says how many, up to 100 |
| `fuse runs show` | The steps of a run, its errors and which steps were [undone](UNDO.md). `--full` adds the input and output of each step |
| `fuse runs follow` | Prints the steps as they end, and the result, like `fuse run` |
| `fuse runs cancel` | Stops a run. `--reason` says why |
| `fuse runs retry` | Goes on with a failed run from the step that failed. `--from-start` starts a new run |
| `fuse runs replay` | Runs an ended run again as a new one. See below |

Each takes the id of a run. Without one, it is the last run you started from this computer on that engine.
The list, `show` and `follow` have `--json`.

A [replay](REPLAY.md) runs steps again with their effects, so look first with `--dry-run`:

```bash
fuse runs replay --from calculate-tax --keep send-email --dry-run
```

`--from-failed` starts from the steps that failed, `--input` changes fields of the input, and `--version`
picks a version of the workflow.

## fuse ui

Opens a screen in the terminal with the latest runs, the saved workflows and your servers. It asks the engine
again every 2 seconds.

```text
fuse  production (https://fuse.example.com)
 1 Runs   2 Workflows   3 Servers

  STATE     WORKFLOW      STARTED  TOOK   RUN
> sleeping  send-invoice  12s ago         01a2abbc-472f-786f-9f58-553467807928
  error     daily-report  3m ago   1.2s   01a2abbc-4706-7cdb-88fe-45661a631049
  finished  send-invoice  5m ago   810ms  01a2abbc-46d6-7deb-8ceb-6d6c53ed0565

3 runs
enter steps   c cancel   t retry   p run again   f only failed   tab next   q quit
```

The last line has the keys of each screen. In a run, `d` shows the input and the output of each step. In
Workflows, `r` runs one and `enter` shows its runs. In Servers, `enter` shows another engine, in this window only.

It asks before it cancels, retries or repeats a run, and names the engine. It needs a terminal, so a script
uses `fuse runs` and `fuse run`.

## fuse workflow list

Lists the workflows saved on an engine and which ones are turned off, with `--json` for scripts.

## fuse mcp

Gives an AI agent the [MCP tools](API.md#mcp-server) of an engine, and a guide that teaches it to write, check
and debug workflows. Then you can ask the agent, for example, why the last run failed.

```console
$ fuse mcp install claude
Server: production (https://fuse.example.com)
This will:
  - run: claude mcp add --scope user fuse -- /usr/local/bin/fuse mcp serve production
  - save the guide in /home/ana/.claude/skills/fuse/SKILL.md (read it with: fuse mcp skill)
Go on? [y/N]
```

| Command | What it does |
| --- | --- |
| `fuse mcp install <agent>` | Sets up `claude` (Claude Code), `codex`, `gemini` or `cursor`. It shows each change and asks first |
| `fuse mcp config [server]` | Prints the JSON for another agent |
| `fuse mcp skill` | Prints the guide |
| `fuse mcp serve [server]` | What the agent starts. It passes the tools of the engine on |

| Option of `install` | What it does |
| --- | --- |
| `--server` | A saved server. The default is the current one |
| `--name` | The name in the agent, `fuse` by default. Give each engine its own |
| `-y`, `--yes` | Does not ask. Without a terminal, `install` changes nothing without it |
| `--no-skill` | Does not save the guide |

- The key stays in your saved servers. The settings of the agent hold only the path of `fuse` and the name of the
  server.
- The agent stays with that server when you pick another one with `fuse servers use`. Run `install` again to
  change it.
- The agent can do what the key may do. To let it only look, save the server with a key that has the scope
  `read`.
- After an update that moves the program, or to get the new guide, run `install` again.

## fuse diff and fuse apply

`fuse diff <folder>` shows what differs between the workflow files of a folder and an engine, and
`fuse apply <folder>` publishes it. The guide is [Keep workflows in Git](WORKFLOWS-IN-GIT.md).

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

Without `--server` it works offline, with the built-in packages. With it, give a
[saved server](#fuse-servers) or an address:

```bash
fuse workflow validate --server production order.json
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

## fuse media-worker

Does the work of the [media package](packages/media.md#on-another-machine) for engines on other machines, which have its
address in `MEDIA_WORKER_URL`. It listens on `PORT` and has no console and no workflows.

```bash
MEDIA_WORKER_TOKEN=... OBJECT_STORE_DRIVER=s3 PORT=9090 fuse media-worker
```

## fuse migrate

Applies the migrations that the database does not have yet, and stops. The server does the same when it
starts, so use this command to do it before a deploy.

```bash
DB_DRIVER=mysql DB_MYSQL_DSN='fuse:password@tcp(localhost:3306)/fuse' fuse migrate
DB_DRIVER=postgres DB_POSTGRES_DSN='postgres://fuse:password@localhost:5432/fuse' fuse migrate
```

It has no command to go back. Back up the database first.

A database that a newer version of Fuse migrated is left as it is, and Fuse starts with a warning. An older
replica can so restart during a rolling update, and you can go back to the version before. Versions before
v0.36.0 do not start then.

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

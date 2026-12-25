---
name: fuse
description: Build, check, run and debug workflows on a Fuse engine. Use when the user mentions Fuse, a Fuse workflow or run, or a JSON file with nodes that have a "function" such as fuse/pkg/http/request.
---

# Fuse

Fuse is a workflow engine. A workflow is a JSON file, the schema: nodes call functions, and edges say what
runs next and which values go in. The engine saves the schema, runs it, keeps the output of each step, and
retries, waits and continues after a restart.

## Before you change anything

- An engine may be production. The instructions of the MCP server `fuse` name the engine it uses. On the
  command line, `fuse servers` marks the current one with `*`.
- Ask the user before you save, run, cancel, retry, replay, turn off or delete on an engine
  that is not on this computer. A run sends real messages and changes real data.
- To try something, use an engine in memory: `fuse dev` starts one at http://localhost:9090 and forgets
  everything when it stops. Then add `--server local` to the commands.
- Never write a key or a password in a schema, and never print one. Use the sources `secret` and
  `credential`, and ask the user to save the value.

## Tools

Use the tools of the MCP server `fuse` when you have them, and otherwise the command line. The commands take
`--json`, and `fuse <command> --help` explains each one.

| To | MCP tool | Command |
| --- | --- | --- |
| Find a function and its inputs | `list_packages`, `get_package` | |
| Check a schema | `validate_schema` | `fuse workflow validate file.json` |
| Save it | `upsert_schema` | `fuse diff folder`, then `fuse apply folder` |
| Run it | `trigger_workflow` | `fuse run <workflow> --input '{"a": 1}'` |
| See each step | `get_workflow_trace` | `fuse runs show <run>` |
| Find runs | `list_workflows` | `fuse runs --status error` |
| Continue after a failure | `retry_workflow` | `fuse runs retry <run>` |
| Answer a run that waits | `list_awakeables`, `resolve_awakeable` | |

## Write a workflow

1. Read the functions you need with `get_package`. Never guess the name of a function, an input or an output.
2. Write the schema, and check it until it has no problems.
3. Run it on `fuse dev` with a small input, and read the trace.
4. When the workflows are files in a repository, change the file and publish it with `fuse apply`. A change
   made only on the engine is lost with the next publish.

This one takes a list of items, adds up the total and picks a branch:

```json
{
  "id": "order-total",
  "name": "Order total",
  "nodes": [
    { "id": "start", "function": "fuse/pkg/debug/nil" },
    { "id": "total", "function": "fuse/pkg/data/transform" },
    { "id": "check", "function": "fuse/pkg/logic/if" },
    { "id": "large", "function": "fuse/pkg/debug/nil" },
    { "id": "small", "function": "fuse/pkg/debug/nil" }
  ],
  "edges": [
    {
      "id": "start-to-total",
      "from": "start",
      "to": "total",
      "input": [
        { "source": "flow", "variable": "start.items", "mapTo": "data" },
        { "source": "schema", "value": { "total": "sum(map(data, #.price * #.quantity))" }, "mapTo": "fields" }
      ]
    },
    {
      "id": "total-to-check",
      "from": "total",
      "to": "check",
      "input": [
        { "source": "flow", "variable": "total.result.total", "mapTo": "total" },
        { "source": "schema", "value": "total > 1000", "mapTo": "expression" }
      ]
    },
    {
      "id": "check-to-large",
      "from": "check",
      "to": "large",
      "conditional": { "name": "if-true", "value": true }
    },
    {
      "id": "check-to-small",
      "from": "check",
      "to": "small",
      "conditional": { "name": "if-false", "value": false }
    }
  ]
}
```

- **Start.** Exactly one node has no edge into it. The input of the run is its output, so other nodes read it
  as `start.items`.
- **Inputs** are on the edge. `source` is `schema` for a fixed `value`, `flow` for the output of an earlier
  node (`variable` is `node.field`), and `secret` or `credential` for a saved one (`variable` is its name).
  `mapTo` is the input of the function.
- **Conditions.** Every edge that matches is followed, and one without `conditional` always matches. Only
  a function that chooses between edges, such as `fuse/pkg/logic/if`, has conditions.
- **Errors.** `retry` on a node repeats it. An edge with `"onError": true` is followed when it still fails.
  Without one the run ends in error.
- **Lists.** `system/foreach` runs a branch for each item: map `loop.item` on the edge with
  `"conditional": { "name": "each", "value": "each" }`, and `loop.results` on the one with `done`.
- **Waiting.** `system/sleep` waits for a time, and `system/wait` until someone answers.

## Find out why a run failed

1. `get_workflow_trace` or `fuse runs show <run>` gives the step that failed and its message.
2. Compare the input of that step with what `get_package` says the function takes. A wrong type fails the
   step, and a missing value arrives as nothing.
3. Correct the schema and check it. `retry_workflow` continues from the failed step with the schema the run
   started with. `replay_workflow` can run it again with the corrected one.
4. When the engine does not answer or refuses the key, run `fuse doctor` and show its answer to the user.

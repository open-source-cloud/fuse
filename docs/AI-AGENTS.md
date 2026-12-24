# AI agents

`fuse/pkg/ai/agent` gives a model a task and a set of tools, and lets it work until it has an answer.
Tools are functions of the engine, functions with some inputs fixed by the node
([ADR-0042](adr/0042-agent-tool-credentials-bound-on-the-node.md)) and tools of MCP servers
([mcp.md](packages/mcp.md)).

```json
{
  "nodes": [
    { "id": "start", "function": "fuse/pkg/debug/nil" },
    { "id": "research", "function": "fuse/pkg/ai/agent" }
  ],
  "edges": [
    {
      "id": "e1", "from": "start", "to": "research",
      "input": [
        { "source": "schema", "mapTo": "input", "value": "Find the three slowest suppliers and write to each of them" },
        { "source": "schema", "mapTo": "allowedTools", "value": ["fuse/pkg/http/request", "fuse/pkg/logic/sum"] },
        { "source": "schema", "mapTo": "maxIterations", "value": 40 },
        { "source": "schema", "mapTo": "timeout", "value": "2h" }
      ]
    }
  ]
}
```

## Limits

| Input | Default | Maximum | What it counts |
| --- | --- | --- | --- |
| `maxIterations` | 10 | 100 | Model answers. |
| `timeout` | `5m` | `720h` | Working time. The time the engine was down does not count. |

Both cover the whole run, including what happened before a restart. The node's own execution timeout,
if it has one, applies too.

## When the engine restarts

With MySQL or PostgreSQL, a run is saved as it goes. After a crash or a deploy, any replica continues
it from the last saved turn. Finished tool calls are not run again.

A tool that was running at that moment is the hard case, because nobody knows if it took effect:

- A tool that is safe to repeat runs again. These are functions that only compute or read, imported
  API functions that use `GET` or `HEAD`, and MCP tools marked as read only or idempotent.
- Any other tool is **not** run again. The agent reads that the call is not confirmed, can check with
  another tool, and is asked to say so in its answer. The same call with the same arguments is refused
  for the rest of the run.

If a repeat would cost money, also send an idempotency key to the service you call. A model that
changes the arguments a little makes a different call.

The `steps` output lists every tool call of the run with its result or error, the unconfirmed ones
included.

A function of your own package can say that it is safe to repeat with `"repeatable": true` in its
metadata. Leave it out if you are not sure.

The reasons behind this are in [ADR-0070](adr/0070-agent-runs-survive-a-restart.md).

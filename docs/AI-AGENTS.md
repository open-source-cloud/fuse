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
| `timeout` | `5m` | `720h` | Working time. The time the engine was down, or the agent waited for a slow tool, does not count. |

Both cover the whole run, including what happened before a restart. The node's own execution timeout,
if it has one, applies too.

## Slow tools

An agent can use tools that take minutes, or weeks. It stops, the engine runs the call, and the agent
goes on when the outcome is there. Nothing runs in between, and a restart changes nothing.

| Function | What the model fills in | What the node must bind |
| --- | --- | --- |
| `system/sleep` | `duration`, `reason` | |
| `system/wait` | `timeout` | |
| `system/subworkflow` | `input` | `schemaId` |
| `fuse/pkg/approval/request` | `title`, `message`, `expiresIn` | `approvers`, and the e-mail or WhatsApp account |
| `fuse/pkg/ocr/tesseract` | `file`, `pages`, `languages`, `layout` | |
| `fuse/pkg/ocr/datalab`, `datalab-extract` | `file`, `pages`, `mode`, `schema` | `apiKey` |
| `fuse/pkg/fiscal/read-any-xml` | `file` | |

They are offered only when the node names them. The ones without a bound input go in `allowedTools`,
the others in `toolBindings`:

```json
{
  "source": "schema", "mapTo": "toolBindings",
  "value": [
    {
      "function": "system/subworkflow",
      "name": "issue_invoice",
      "description": "Issue an invoice. input: customer (string), amount in cents (integer)",
      "bind": { "schemaId": "issue-invoice" }
    },
    {
      "function": "fuse/pkg/approval/request",
      "name": "ask_finance",
      "description": "Ask the finance team. Always do this before issuing an invoice above 1000.00",
      "bind": {
        "approvers": ["finance@example.com"],
        "emailFrom": "fuse@example.com",
        "emailHost": "smtp.example.com",
        "emailUsername": "{{credential:smtp.username}}",
        "emailPassword": "{{credential:smtp.password}}"
      }
    }
  ]
}
```

- `name` and `description` are what the model reads. With a name, the same function can be offered
  several times.
- The calls of one turn run in order. Calls after a slow one wait for it. Sub-workflows asked for in
  one turn run side by side.
- An approval that is rejected or expires is an answer the agent reads, not a failure, unless the node
  binds `onReject` to `fail`. The prompt is not a safeguard: when an action must never happen without
  approval, put the approval in the graph, or inside the sub-workflow that acts.
- What `system/wait` waits for is listed at `GET /v1/workflows/{workflowID}/awakeables` and answered at
  `POST /v1/awakeables/{awakeableID}/resolve`.
- A sub-workflow that fails is an error the agent reads. Workflows can start other workflows at most 8
  levels deep.

The reasons are in [ADR-0071](adr/0071-the-engine-runs-the-slow-tools-of-an-agent.md).

## Conversations

By default an agent knows nothing of earlier executions. With the `conversation` input it does: runs that
give the same id share what was said and done before.

```json
{ "source": "flow", "variable": "start.contextId", "mapTo": "conversation" }
```

- An id has up to 128 characters. It belongs to one workflow and one environment, so the same id in
  another workflow is another conversation.
- **Whoever can choose the id can read the conversation through the agent.** Take it from a source you
  trust, not from the text of a message.
- Each message is its own execution, with its own limits. When it ends well, its messages and tool
  results join the conversation. A message that failed or was cancelled is left out.
- The agent reads the latest turns that fit in `maxContextTokens` (32000 without it). Older ones stay
  stored, and are not read.
- A second message can come while the first one still waits, for example for an approval. It is answered
  at once, and the agent is told what is still open.
- Conversations are kept until they are deleted, also after `EXECUTION_RETENTION` deleted the
  executions. `CONVERSATION_RETENTION` deletes the ones that nobody used for that long.

To talk to an agent over HTTP, see [the chat API](API.md#chat-with-an-agent). A workflow published over
[A2A](API.md#publish-a-workflow-as-an-agent-a2a) gets the same `contextId`, so the mapping above also gives
other agents a conversation. The reasons are in [ADR-0072](adr/0072-chat-with-agents.md).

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

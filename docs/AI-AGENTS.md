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

## Many tools

Every tool an agent has is part of each request to the model. With more than a few dozen that costs money on every
turn, models choose worse, and some providers refuse more than 128. With `toolSearch` the agent looks for its tools:

```json
{ "source": "schema", "mapTo": "toolSearch", "value": true }
```

The model then sees one tool, `tool_find`, with the names of the groups. It searches with a few words, and the
functions it found are offered from its next turn on, until the end of the run.

- With `allowedTools`, it finds the functions of the list.
- Without a list it finds **every function that can be a tool**, also the ones of imported packages, `fuse/pkg/data`
  and the slow ones. Only `system/wait` has to be named. Do this only when whoever talks to the agent may use
  all of them.
- The tools of `toolBindings`, `mcpServers`, `agents` and `workflows` are always offered. Functions that take a
  credential need an [account](#accounts) or a binding.

The reasons are in [ADR-0115](adr/0115-agents-find-their-tools.md).

## Accounts

An account gives the agent the functions of a package, with the credential filled in by the engine:

```json
{
  "source": "schema", "mapTo": "accounts",
  "value": [
    {
      "name": "office",
      "package": "fuse/pkg/email",
      "description": "The mailbox of the office",
      "bind": {
        "host": "smtp.example.com",
        "username": "{{credential:smtp.username}}",
        "password": "{{credential:smtp.password}}",
        "from": "office@example.com"
      }
    },
    { "name": "news", "package": "fuse/pkg/resend", "bind": { "apiKey": "{{credential:resend.apiKey}}" } }
  ]
}
```

- The tools are named after the account, such as `office_send` and `news_emails_send`. Several accounts can use the
  same package. With `toolSearch` the model has to find them, and without it one account may add 64 at most.
- `package` is one package, or the start of several, such as `fuse/pkg/resend` or `fuse/pkg/cloudflare`. `functions`, such as
  `["emails/send"]`, keeps only some of them.
- The model never sees the credential or an input that decides where it is sent, such as `host`, also when the node
  leaves it out. Bind any other input, such as `from`, to take the choice away from the model.
- Packages: `email`, `resend`, `whatsapp`, `telegram`, `gdrive`, `aws`, `gcp`, `azure`, `cloudflare`, `sftp`, `sql`, `elevenlabs`,
  `higgsfield` and `ocr`. An agent never gets the functions for API keys and webhooks, nor `ssh/exec`.
- Files that these functions save go to `agent-files/<workflow id>/`.
- A [workflow the agent writes](#agents-that-write-workflows) can use the same tools as steps.

## Ask before acting

With `confirm` a person agrees to every call that sends, writes, deletes or spends something outside the engine:

```json
{ "source": "schema", "mapTo": "confirm", "value": true }
```

The agent stops, and `GET /v1/workflows/{workflowID}/awakeables` shows the question:

```json
{
  "awakeableId": "0b0f3c1e-7f55-4f0a-9d8c-2f9a7c1d6e11",
  "confirm": {
    "tool": "office_send",
    "function": "fuse/pkg/email/send:office",
    "arguments": { "to": ["ana@example.com"], "subject": "Your invoice", "text": "..." }
  }
}
```

Answer at `POST /v1/awakeables/{awakeableID}/resolve` with `{"data": {"approved": true}}`, or with `false` and a `note` that
the agent reads. Only `true` runs the call. After 24 hours without an answer it does not run.

- Reading needs no answer. Requests with GET or HEAD count as reading. Imported functions, functions of workers and
  tools of MCP servers are asked about unless they say that they can be repeated.
- Questions come one at a time.
- Before it runs a workflow it wrote, the agent asks once, and `steps` lists the ones that act. A workflow that a person
  turned on runs without a question.
- Whoever may call the API can answer. Show the arguments to the person as text, since a model wrote them.

Without `confirm` the agent acts by itself. Texts it reads, such as an e-mail or a page, may try to make it do so.
The reasons are in [ADR-0116](adr/0116-accounts-and-questions-of-an-agent.md).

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
| `fuse/pkg/media/render`, `animate`, `audio`, `frame`, `image`, `info` | The inputs of the [media package](packages/media.md) | |
| Functions that [workers](WORKERS.md) take | Their inputs | |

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

## Memory across conversations

A conversation has an end. With the `memory` input an agent also remembers a person, or anything else with an
id, in every conversation:

```json
{ "source": "flow", "variable": "start.data.customerId", "mapTo": "memory" }
```

Over [the chat API](API.md#chat-with-an-agent), `data` has what your app sent in `forwardedProps`.

- When a run ends well, its question and its answer are remembered, as text of up to 4000 characters each.
  Tool calls and their results are not.
- The next runs with the same id get up to ten earlier messages that share the most words with the new one.
  The agent can look for more with the tool `load_memory`, among the latest 1000 messages.
- The search is by word, not by meaning.
- It also helps in one long conversation: what no longer fits in `maxContextTokens` can still be found.
- An id has up to 128 characters. It belongs to one workflow and one environment.
- **Whoever can choose the id can read the memory through the agent.** Let your server set it, never the
  person or the text of a message.
- The memory is personal data. It stays when conversations and executions are deleted:

| Request or setting | What it does |
| --- | --- |
| `GET /v1/schemas/{schemaID}/memories/{memoryID}` | Shows the latest 1000 messages, newest first |
| `DELETE /v1/schemas/{schemaID}/memories/{memoryID}` | Deletes all of them |
| `AGENT_MEMORY_RETENTION` | Deletes each message at that age, for example `8760h`. Without it they are kept |

Both requests take `?environment=`, and use the engine's default without it. The reasons are in
[ADR-0074](adr/0074-memory-across-conversations.md).

## Agents that ask other agents

An agent can ask agents of other workflows, as a person asks a colleague:

```json
{
  "source": "schema", "mapTo": "agents",
  "value": [
    { "schemaId": "billing", "name": "billing", "description": "Knows invoices and payments of a customer" },
    { "schemaId": "legal", "description": "Knows our contracts and the law" }
  ]
}
```

- Each one is a workflow with an agent of its own, such as [one that serves chats](API.md#chat-with-an-agent):
  it maps `message` and `contextId` of its trigger. It does not have to be open to the outside. The trigger
  input also has `askedBy`, the workflow id of the agent that asks.
- `description` is required, and `name` is `schemaId` without it. The model reads both, and writes only a
  message. It cannot ask an agent the node does not name.
- The answer is the `a2a.output` of the other workflow, or the output of its last nodes. Of an agent node
  that is only its answer.
- The two agents have a conversation of their own. It lasts as long as the conversation of the agent that
  asks, or one run without one.
- The other agent has its own model, tools, limits and trace. Its spending counts for its own workflow.
- Asking is a slow tool. The other agent may take a week, and a restart changes nothing. Agents asked in one
  turn work side by side.
- An agent cannot ask one that is waiting for its answer. It is told to answer with what it knows, or with its
  question. Together with the limit of 8 levels, this ends every chain.
- Cancelling a workflow cancels the agents it asked.
- An agent that is asked and has `confirm` [asks a person](#ask-before-acting) in its own run.
  `GET /v1/workflows?parentId={workflowID}` lists the runs that an agent started, with their state.

To let an agent choose the next step of a process, offer each step as a workflow with `system/subworkflow` in
`toolBindings`. To ask an agent outside this engine, see [a2a](packages/a2a.md). The reasons are in
[ADR-0073](adr/0073-agents-ask-other-agents.md).

## Agents that write workflows

An agent can write workflows of its own, run them, read why a run failed, correct them and run them again. You
say what you want, and it builds it. This is off until the node has `workflows`:

```json
{ "source": "schema", "mapTo": "workflows", "value": { "timeout": "30m", "maxRuns": 20 } }
```

Both fields are optional, and `{}` turns it on. `timeout` is the longest one run of such a workflow may take
(`10m` by default, up to `720h`). `maxRuns` is how many runs the agent may start in one run of its own (20 by
default, up to 200).

| Tool | What the agent does with it |
| --- | --- |
| `workflow_steps` | Finds the functions it can use, with their inputs, outputs and edges |
| `workflow_save` | Saves a workflow or a new version, and reads what is wrong with it |
| `workflow_list`, `workflow_read`, `workflow_delete` | Looks after the workflows it wrote |
| `workflow_run` | Runs one and waits for its end. `sameInputAs` repeats an earlier run with the current version |
| `workflow_runs`, `workflow_run_details` | Sees its runs, and what each step got and gave |

What it cannot do:

- **Use anything it does not have as a tool.** The steps are the functions of `allowedTools` and `toolBindings`,
  plus the ones that only choose, repeat, wait or compute (`if`, `foreach`, `sleep`, and the data, statistics and
  analysis packages). Always write `allowedTools`: without it, the agent and its workflows get every common tool.
- **See or choose a credential.** A step uses a binding by its name, and the engine fills in the bound inputs.
- **Make a workflow start by itself.** A person approves that first, as below, or edits the workflow.
- **Change a workflow that a person edited.** From the first edit it is yours, and the agent leaves it alone.

An owner has up to 20 workflows, of up to 50 nodes each. The owner is the `memory` of the node or, without one,
its `conversation`, so a person does not see what an agent wrote for another. The ids start with `agent-`, and
each version says which run wrote it. The runs that the agent starts send no failure notices.

A workflow can call a tool many more times than the agent would, for example once for each item of a long list.
Do not give the agent a tool that must not be called often. The reasons are in
[ADR-0112](adr/0112-agents-write-workflows.md).

### Let it start by itself, after a person approves

With `turnOn`, the agent can ask for a schedule or a webhook for a workflow it wrote. The people you name get an e-mail
or a WhatsApp message with a link. The workflow is turned on only when one of them approves:

```json
{ "source": "schema", "mapTo": "workflows", "value": {
  "turnOn": {
    "approval": {
      "approvers": ["ana@example.com"],
      "language": "en",
      "emailDriver": "resend",
      "emailFrom": "fuse@example.com",
      "emailApiKey": "{{credential:resend.apiKey}}"
    },
    "minInterval": "1h",
    "webhookToken": "{{secret:ORDERS_HOOK}}"
  }
} }
```

| Field | What it does |
| --- | --- |
| `approval` | Who decides and how they are asked: the inputs of `fuse/pkg/approval/request`, without `title`, `message` and `onReject`. `approvers` is required, and the engine needs `PUBLIC_URL` |
| `minInterval` | The shortest time between two starts of a schedule. `1h` by default, `1m` at least |
| `webhookToken` | What callers of a webhook send as `Authorization: Bearer`. It must be a reference to a secret or a credential. Without it, they send an API key with the `write` scope |

The question is written by the engine: when the workflow starts, what each step does and with which values, and the
reason the agent gave, in quotes. The agent waits for the answer as it does for any slow tool, for up to `expiresIn`
(72 hours by default).

- The approval is for the version the person saw. When the agent saves a new one, the workflow is off again and the
  agent has to ask again.
- `workflow_turn_off` needs no approval. You can turn a workflow off too, as any other.
- The address of a webhook is `/v1/hooks/` and the id of the workflow. The body of the request is the input of the run.
- These runs use the environment of the agent, and send failure notices as other workflows do.
- A workflow that is on goes on with the tools it was approved with, also after you take one away from the agent.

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

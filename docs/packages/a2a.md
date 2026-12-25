# Agent2Agent

Package id: `fuse/pkg/a2a`

Calls an agent that speaks the [Agent2Agent](https://a2a-protocol.org) protocol (A2A), versions 1.0 and
0.3, whatever it was built with. To let other agents call a workflow, see
[Publish a workflow as an agent](../API.md#publish-a-workflow-as-an-agent-a2a).

## Functions

| Function | What it does |
| --- | --- |
| `fuse/pkg/a2a/send` | Sends a message and waits for the agent's task to end |
| `fuse/pkg/a2a/get-task` | Reads a task |
| `fuse/pkg/a2a/cancel-task` | Asks the agent to cancel a task |

### Common inputs

| Input | Type | Required | Notes |
| --- | --- | --- | --- |
| `url` | string | yes | Address of the agent, or the full URL of its agent card. Written in the schema or from a credential, never from flow data |
| `token` | string | no | Sent as `Authorization: Bearer <token>`. Map it from a credential |
| `headers` | map | no | Extra HTTP headers, such as an API key |
| `timeout` | int | no | Seconds to wait for the agent, default 300 |

With only a host in `url`, the card is read from `/.well-known/agent-card.json`.

### `send`

| Input | Type | Notes |
| --- | --- | --- |
| `message` | string | Text for the agent. Required unless there is `data` |
| `data` | map | Structured data for the agent |
| `contextId` | string | Conversation to continue |
| `taskId` | string | Task to answer, after one that returned `input-required` |
| `wait` | bool | Default true. With false the node ends at once, with the `taskId` |

### `get-task` and `cancel-task`

Input: `taskId`.

### Output

- `taskId` and `contextId`. `taskId` is empty when the agent answered without a task
- `state`: `submitted`, `working`, `completed`, `failed`, `canceled`, `rejected`, `input-required` or
  `auth-required`
- `text`: the text of the answer, or the agent's question when it needs input
- `data`: the structured parts of the answer
- `files`: `name`, `mediaType`, and `url` or `content` in base64
- `truncated`: true when the answer was larger than 1 MiB and part of it was left out

`send` fails the node when the task fails, is canceled or is rejected, and when the time is over. The output
is kept, so the `taskId` can still be read with `get-task`. A task in `input-required` does not fail the
node: send the answer with a second node, with the `taskId` and `contextId` of the first.

When a step runs again after a restart it sends the same message id, so an agent that recognizes repeated
messages, as FUSE does, returns the task it already has. For the same reason, a retry of a node whose task
failed can get the same failed task back from such an agent.

## Network

Nodes only connect to public addresses, checked after the name is resolved. To call an agent on a private
network, name the network:

| Variable | Default | Notes |
| --- | --- | --- |
| `A2A_ALLOWED_PRIVATE_NETWORKS` | empty | Comma separated networks in CIDR form, for example `10.20.0.0/16` |

The connection is direct: `HTTPS_PROXY` is not used.

The token and headers only go to the host in `url`. When the agent card sends calls to another host and the
node has a token or headers, the node fails and names that host.

## Example

```json
{
  "id": "to-ask",
  "from": "trigger",
  "to": "ask",
  "input": [
    { "source": "credential", "variable": "research-agent.url", "mapTo": "url" },
    { "source": "credential", "variable": "research-agent.token", "mapTo": "token" },
    { "source": "flow", "variable": "trigger.question", "mapTo": "message" }
  ]
}
```

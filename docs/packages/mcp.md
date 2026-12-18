# MCP client package (`fuse/pkg/mcp`)

Calls tools on any server that speaks the [Model Context Protocol](https://modelcontextprotocol.io)
over Streamable HTTP. One package gives workflows access to every service that already ships an
MCP server.

This is the client side. The engine's own MCP server (agents operating the engine) is #105.

## Functions

| Function | What it does |
| --- | --- |
| `fuse/pkg/mcp/call` | Calls one tool with arguments and returns its result |
| `fuse/pkg/mcp/list-tools` | Lists the tools a server offers, with their input schemas |

### Common inputs

| Input | Type | Required | Notes |
| --- | --- | --- | --- |
| `url` | string | yes | Streamable HTTP endpoint, for example `https://mcp.example.com/mcp` |
| `token` | string | no | Sent as `Authorization: Bearer <token>`. Map it from a credential |
| `headers` | map | no | Extra HTTP headers |
| `timeout` | int | no | Seconds for connect and call, default 30 |

### `call`

Inputs: `tool` (the tool name) and `arguments` (an object that matches the tool's input schema).

Output:

- `text`: the text content of the result, joined by new lines
- `content`: every content item (text, image, resource) as returned by the server
- `structured`: the structured content, when the tool returns one
- `isError`: true when the tool reported an error

A tool that reports an error fails the node with the same output plus `error`, so error edges,
retries (ADR-0022) and timeouts (ADR-0023) apply as for any other node.

### `list-tools`

Output: `tools` (name, title, description, inputSchema) and `count`. Pages are followed.

## Credentials

Keep the server URL and token out of the schema. Save them as a credential (ADR-0031) and map
them on the edge into the node:

```json
{
  "id": "to-call-crm",
  "from": "trigger",
  "to": "call-crm",
  "input": [
    { "source": "credential", "variable": "crm-mcp.url", "mapTo": "url" },
    { "source": "credential", "variable": "crm-mcp.token", "mapTo": "token" },
    { "source": "schema", "value": "create_contact", "mapTo": "tool" },
    { "source": "flow", "variable": "trigger.contact", "mapTo": "arguments" }
  ]
}
```

where `call-crm` is a node with `"function": "fuse/pkg/mcp/call"`.

The token is resolved as a secret, so it shows as `***` in snapshots, traces and logs.

## Agents

`mcp/call` is synchronous, so an `ai/agent` node can use it as a tool like any other function.

## Limits

- Streamable HTTP only. stdio servers are not supported yet.
- One session per call. There is no session reuse across nodes yet.

---
title: For AI agents
description: How an AI agent should read these docs and drive Fuse - llms.txt, Markdown pages and the HTTP API.
---

These docs are written for people first, but every page is also easy for a language model or a
coding agent to read. If you are an agent, this page is for you. If you are a person setting one
up, point it here.

## Reading the docs

| What | Where | When to use it |
| ---- | ----- | -------------- |
| Index | [`/llms.txt`](/llms.txt) | Start here. Short description of Fuse and links to every page. |
| Everything | [`/llms-full.txt`](/llms-full.txt) | The whole site as one Markdown file, for a large context window. |
| Compact | [`/llms-small.txt`](/llms-small.txt) | Same content with less detail, for a small context window. |
| One page | the page URL plus `.md`, for example [`/fuse/quickstart.md`](/fuse/quickstart.md) | When you only need one topic. |

All of these are plain text, built from the same source as the HTML pages, so they are never out
of date with each other.

## Driving the engine

Fuse has no separate interface for agents. An agent uses the same HTTP API as everyone else:

1. Store a workflow schema: `PUT /v1/schemas/{schemaID}`.
2. Start it: `POST /v1/workflows/trigger` with `{"schemaID": "..."}`.
3. Follow it: `GET /v1/workflows/{workflowId}` and `GET /v1/workflows/{workflowId}/snapshot`.
4. When a step waits for an outside answer, send it: `POST /v1/workflows/{workflowID}/execs/{execID}`.

The full list is in the [HTTP API reference](/fuse/reference/api/). A running engine also serves
its OpenAPI description at `/docs`.

## What is coming

- **API keys**, so agents can call a hosted engine safely ([#104](https://github.com/open-source-cloud/fuse/issues/104)).
- **An MCP server in the engine**, so an agent can list, run and follow workflows as tools
  ([#105](https://github.com/open-source-cloud/fuse/issues/105)).

## Rules for agents that contribute code

If you are changing the Fuse repository itself, read
[`AGENTS.md`](https://github.com/open-source-cloud/fuse/blob/main/AGENTS.md) and
[Contributing](/fuse/contributing/) first. Pull requests must say when most of the change was
written by an AI agent.

---
title: How it works
description: The few ideas behind Fuse - workflow, node, edge, package and workflow instance - and what happens when a workflow runs.
---

You need five words to read the rest of these docs.

| Term | What it means |
| ---- | ------------- |
| **Workflow schema** | The definition of a workflow: a JSON graph of nodes and edges. You store it once and run it many times. |
| **Node** | One step. It calls one function, for example `fuse/pkg/logic/sum` or `ai/agent`. |
| **Edge** | A connection from one node to the next. It can carry a condition (run only if...) and map data into the next node's input. |
| **Package** | A group of functions that nodes can call. Fuse ships internal packages; you can register your own, including functions that live in another service and answer over HTTP. |
| **Workflow instance** | One run of a schema, with its own id, state and history. |

## What happens when a workflow runs

1. You **trigger** a schema. Fuse creates a workflow instance and starts at the trigger node.
2. Each node starts as its own **actor**: a small, isolated process that receives a message, does
   its work and replies. Fuse uses the [ergo](https://docs.ergo.services/) actor framework for this,
   the same model Erlang has used for decades to keep telecom systems running.
3. When a node finishes, Fuse follows its **edges**. A condition on an edge is an
   [expr-lang](https://expr-lang.org/) expression, such as `rand > 50`, that decides whether that
   path runs.
4. Edges that leave the same node run in **parallel**. Where paths meet again, a **join** waits for
   them and merges their outputs.
5. If a node fails, Fuse **retries** it with backoff, or follows an **error edge** to a recovery step.
   Nodes and whole workflows can have **timeouts**.
6. Some nodes are **asynchronous**: they pause the workflow until an outside system, or a person,
   sends the result back to Fuse. A workflow can also **sleep** until a given time.
7. Every step is written to a **journal**. If the engine restarts, it replays the journal and
   continues from the last finished step.

## Where things are stored

By default everything lives in memory, which is enough for development and tests. For real use,
point Fuse at PostgreSQL for state and an S3-compatible bucket (or the local file system) for large
payloads. Several Fuse nodes can form a cluster for high availability.

## Why it is built this way

Each of these choices is recorded as an Architecture Decision Record, with the options we
considered. Good starting points:

- [Ergo actor model for workflow execution](/fuse/architecture/0002-ergo-actor-model-for-workflow-execution/)
- [Durable execution journal and replay](/fuse/architecture/0010-durable-execution-journal-and-replay/)
- [Conditional routing with expr-lang](/fuse/architecture/0015-conditional-routing-with-expr-lang/)
- [Retry and error handling model](/fuse/architecture/0022-retry-and-error-handling-model/)
- [All decisions](/fuse/architecture/)

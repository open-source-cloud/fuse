---
title: Quickstart
description: Run Fuse on your machine, send it a workflow and execute it. Takes about five minutes.
---

In this guide you will start the engine, give it a small workflow, run it, and read the result.
You only need [Go 1.26](https://go.dev/dl/) and `make`. No database is required: by default Fuse
keeps everything in memory.

## 1. Start the engine

```bash
git clone https://github.com/open-source-cloud/fuse.git
cd fuse
make run
```

`make run` builds the `fuse` binary and starts the HTTP server on port `9090`. Check that it is up:

```bash
curl http://localhost:9090/health
```

```json
{"message":"OK"}
```

## 2. Send a workflow

A workflow (Fuse calls the stored definition a *schema*) is a JSON graph. The example below,
`examples/workflows/small-test.json`, picks two random numbers in parallel and adds them up:

```text
debug-nil ──> logic-rand-1 (10..100) ──┐
          └─> logic-rand-2 (0..90)  ───┴─> logic-sum
```

Each node names a function, such as `fuse/pkg/logic/rand`. Each edge says which node runs next and
what input it gets. Upload it under the id `small-test`:

```bash
curl -X PUT http://localhost:9090/v1/schemas/small-test \
  -H "Content-Type: application/json" \
  -d @examples/workflows/small-test.json
```

```json
{"schemaId":"small-test"}
```

## 3. Run it

Each run of a schema is a *workflow instance* with its own id:

```bash
curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{"schemaID":"small-test"}'
```

```json
{"schemaId":"small-test","workflowId":"01a28421-ee93-74d2-82ed-fc455bbce86a","code":"OK","environment":"default"}
```

## 4. Read the result

Ask for the status with the `workflowId` you got back:

```bash
curl http://localhost:9090/v1/workflows/<workflowId>
```

```json
{"workflowId":"01a28421-ee93-74d2-82ed-fc455bbce86a","status":"finished"}
```

The snapshot shows every step that ran, with its input and output:

```bash
curl http://localhost:9090/v1/workflows/<workflowId>/snapshot
```

In `nodeRuns` you will see `logic-rand-1` return something like `{"rand":42}`, `logic-rand-2`
return `{"rand":2}`, and `logic-sum` add them.

## Run a workflow without a server

To try a workflow file once and exit, use the CLI. It runs the engine in memory and prints the
snapshot:

```bash
make build
./bin/fuse workflow -c examples/workflows/small-test.json
```

## Next steps

- [How it works](/fuse/concepts/) explains nodes, edges and executions.
- [`examples/workflows/`](https://github.com/open-source-cloud/fuse/tree/main/examples/workflows)
  has workflows for branching, parallel steps, retries, error paths, timeouts, sub-workflows and AI nodes.
- [Docker](/fuse/deploy/docker/) and [Kubernetes](/fuse/deploy/kubernetes/) when you want to run it for real.

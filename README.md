<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/brand/fuse-logo-dark.svg">
    <img alt="FUSE" src="docs/images/brand/fuse-logo-light.svg" width="280">
  </picture>
</p>

# FUSE

[![CI](https://github.com/open-source-cloud/fuse/actions/workflows/ci.yml/badge.svg)](https://github.com/open-source-cloud/fuse/actions/workflows/ci.yml)
[![E2E](https://github.com/open-source-cloud/fuse/actions/workflows/e2e.yml/badge.svg)](https://github.com/open-source-cloud/fuse/actions/workflows/e2e.yml)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/open-source-cloud/fuse)](go.mod)

**FUSE** is an open-source workflow engine built on the [ergo actor model](https://docs.ergo.services/). Each workflow step runs as an isolated actor with message passing, supervision, and fault tolerance — designed for **AI workflows**, **agentic orchestration**, and **event-driven automation**.

Built and maintained by [Uranus Technologies](https://uranus.com.br). It runs anywhere and is 100% container and Kubernetes compatible: run the binary or the Docker image on any machine, deploy to any Kubernetes cluster with the Helm chart, or use a PaaS such as [Laravel Cloud](deploy/laravel-cloud/README.md). It is meant to be driven through its HTTP API by people, other systems and AI agents.

> **We're looking for contributors.** See [#111](https://github.com/open-source-cloud/fuse/issues/111) and the [roadmap](docs/ROADMAP.md).

## Roadmap

1. **Reliable**: a trustworthy end-to-end pipeline, data retention and published load numbers.
2. **In real use**: a real process in production, with approvals, AI on adk-go, and packages for documents, data, files and SSH.
3. **Version 1.0**: a stable API, guides and workflow templates.
4. **Long-running agents**: only if a real use needs it.

Details and exit criteria in [docs/ROADMAP.md](docs/ROADMAP.md).

## Features

- **Graph-based workflows** — Define automation pipelines as directed graphs of nodes and edges
- **Actor-per-node execution** — Each node runs as an independent ergo actor with supervision and fault isolation
- **Control flow** — Conditional branching (expr-lang), parallel execution, join/merge strategies, graph-level loops, sub-workflows
- **Resilience** — Configurable retries with backoff, per-node and workflow-level timeouts, error edges for recovery paths
- **Durable execution** — Journal-based state persistence, crash recovery, and resume from last checkpoint
- **Async nodes** — External completion via HTTP callback for human-in-the-loop and long-running steps
- **Awakeables** — Durable sleep and wait-for-event primitives
- **Schema versioning** — Version, activate, and rollback workflow definitions
- **High availability** — Multi-node clustering with ergo, claim-based workflow distribution, etcd or static peer discovery
- **AI nodes**: LLM chat, agents with tools, structured output and usage tracking in the core ([data nodes](docs/AI-DATA.md): `ai/extract`, `ai/transform`, `ai/classify`, `ai/decide`)
- **Data models**: named, versioned JSON Schemas to validate data and map SQL rows to objects ([data models](docs/DATA-MODELS.md))
- **Fiscal notes**: NF-e, NFC-e and NFS-e XML read by code, with a model only to find fields in unknown layouts ([fiscal](docs/packages/fiscal.md))
- **Helm chart** — Production-ready Kubernetes deployment (standalone or clustered StatefulSet)
- **Runs anywhere**: static binary and a small Alpine image, 100% container and Kubernetes compatible; also runs on Laravel Cloud

## Architecture

<p align="center">
  <img src="docs/images/architecture.svg" alt="FUSE Architecture" width="100%">
</p>

### How it works

1. **Define** a workflow schema as a JSON graph of nodes and edges
2. **Register** function packages that nodes reference (internal Go functions or external HTTP services)
3. **Trigger** a workflow instance via the REST API
4. The engine walks the graph: each node spawns as an actor, executes its function, and routes output along edges
5. Conditional edges evaluate expressions (expr-lang) to choose the next path
6. Parallel branches fan out to concurrent actors, then merge at join nodes
7. Failed nodes retry or route through error edges to recovery paths
8. Async nodes pause execution and resume when an external system calls back

## Quick start

**Prerequisites:** Go 1.26+, Make

```bash
# Clone
git clone https://github.com/open-source-cloud/fuse.git
cd fuse

# Build and run
make build
make run        # Starts server on port 9090 with debug logging
```

The API is available at `http://localhost:9090`. Interactive Swagger docs at `http://localhost:9090/docs`.

### Run with infrastructure

For PostgreSQL, S3 (rustfs), and etcd:

```bash
make infra-up   # Start PG + S3 + etcd
make run        # Run FUSE on host against local infra
```

### Docker

```bash
make dkb        # Build image (fuse-app:dev)
make dkx        # Run container on port 9090
```

### HA cluster (3 nodes)

```bash
make ha-up      # Build + start 3 FUSE nodes + PG + S3 + etcd
make ha-down    # Tear down
```

## API

| Method | Path | Description |
| ------ | ---- | ----------- |
| `GET` | `/health` | Health check |
| `POST` | `/v1/workflows/trigger` | Start a workflow instance |
| `PUT` | `/v1/schemas/{schemaID}` | Create or update a workflow schema |
| `GET` | `/v1/schemas/{schemaID}` | Get a workflow schema |
| `GET` | `/v1/packages` | List function packages |
| `GET` | `/v1/packages/{packageID}` | Get a package |
| `PUT` | `/v1/packages/{packageID}` | Register or update a package |
| `GET`/`PUT`/`DELETE` | `/v1/data-models/{model}` | Read, save or delete a [data model](docs/DATA-MODELS.md) |
| `POST` | `/v1/data-models/{model}/from-sql` | Make a data model from a table or query |
| `POST` | `/v1/workflows/{workflowID}/execs/{execID}` | Submit async function result |
| `GET` | `/v1/workflows/{workflowID}/awakeables` | List what a workflow is waiting on |
| `POST` | `/v1/awakeables/{awakeableID}/resolve` | Answer a waiting workflow |
| `GET` | `/v1/workflows/{workflowID}/approvals` | List the human approvals of a workflow |

Full API documentation: [docs/API.md](docs/API.md) | Swagger UI: `http://localhost:9090/docs`

### Example: trigger a workflow

```bash
# 1. Upload a schema
curl -X PUT http://localhost:9090/v1/schemas/my-workflow \
  -H "Content-Type: application/json" \
  -d @examples/workflows/small-test.json

# 2. Trigger execution
curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{"schemaID": "my-workflow"}'
```

See [`examples/workflows/`](examples/workflows/) for more schema examples including conditional branching, parallel execution, retries, error edges, timeouts, sub-workflows, awakeables, and human approvals.

### Go SDK

Go applications can call the engine with [`pkg/fuse`](pkg/fuse), a client for the HTTP API
with no dependencies outside the standard library:

```go
import "github.com/open-source-cloud/fuse/pkg/fuse"

client, err := fuse.NewClient("http://localhost:9090", fuse.WithAPIKey(os.Getenv("FUSE_API_KEY")))
if err != nil {
	return err
}
run, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: "my-workflow"})
if err != nil {
	return err
}
status, err := client.WaitForWorkflow(ctx, run.WorkflowID, time.Second)
```

It covers every `/v1` route. See the [package docs](pkg/fuse/doc.go) and
[ADR-0038](docs/adr/0038-go-sdk-over-the-http-api.md) for why it is HTTP only.

## Workflow execution

<p align="center">
  <img src="docs/images/workflow-execution.svg" alt="Workflow Execution Flow" width="100%">
</p>

## Testing

FUSE has a comprehensive 4-layer test strategy:

| Layer | Scope | What it validates |
| ----- | ----- | ----------------- |
| **Unit** | 100 test files across `pkg/` and `internal/` | Table-driven tests, Arrange-Act-Assert pattern |
| **Functional** | Contract tests against real PostgreSQL | Repository behavior, SQL migrations, data integrity |
| **E2E fast** | Full stack (3 FUSE nodes + PG + S3 + etcd) | Workflow execution, resilience, orchestration |
| **E2E slow** | Long-running scenarios (main branch only) | Persistence, integration, stress testing |

```bash
make test               # Unit tests
make test-functional    # Functional tests (requires PostgreSQL)
make test-benchmark     # Benchmark tests
make e2e-local          # Full E2E suite (builds Docker, starts infra)
```

## CI/CD Pipeline

<p align="center">
  <img src="docs/images/ci-cd-pipeline.svg" alt="CI/CD Pipeline" width="100%">
</p>

Container images are published to [Docker Hub `uranustechnologies/fuse`](https://hub.docker.com/r/uranustechnologies/fuse) on every release. The Helm chart is published separately as OCI [`uranustechnologies/fuse-chart`](https://hub.docker.com/r/uranustechnologies/fuse-chart) so the image repo is not overwritten by chart pushes.

## Deployment

FUSE ships with a Helm chart for Kubernetes. Supports `standalone` (Deployment) and `cluster` (StatefulSet with ergo clustering) modes.

```bash
helm install fuse ./deploy/helm/fuse \
  --namespace fuse --create-namespace \
  --set image.tag=latest
```

Full deployment guide: [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)

### Laravel Cloud

FUSE also runs on [Laravel Cloud](https://cloud.laravel.com) as a Go application with Serverless Postgres. Keep it at one replica until [#103](https://github.com/open-source-cloud/fuse/issues/103) lands. Runbook: [deploy/laravel-cloud/README.md](deploy/laravel-cloud/README.md)

## Tech stack

| Component | Technology |
| --------- | ---------- |
| Language | Go 1.26 |
| Actor model | [ergo.services](https://docs.ergo.services/) |
| Dependency injection | [uber-go/fx](https://github.com/uber-go/fx) |
| CLI | [cobra](https://github.com/spf13/cobra) |
| HTTP routing | [gorilla/mux](https://github.com/gorilla/mux) |
| Database | PostgreSQL 17 (pluggable, in-memory for dev) |
| Object store | S3-compatible (pluggable, in-memory for dev) |
| Service discovery | etcd (for cluster mode) |
| Logging | [zerolog](https://github.com/rs/zerolog) |
| API docs | [swag](https://github.com/swaggo/swag) (Swagger 2.0) |
| Testing | [testify](https://github.com/stretchr/testify), [gotestsum](https://github.com/gotestyourself/gotestsum) |
| Linting | [golangci-lint v2](https://golangci-lint.run/) |
| Container | Alpine 3.25, with Tesseract for OCR |

## Project structure

```
cmd/fuse/                  CLI entrypoint (server, workflow, mermaid, migrate, seed)
internal/
  app/config/              Configuration (env vars with struct tags)
  app/di/                  Dependency injection modules (uber-go/fx)
  actors/                  ergo actor implementations
  handlers/                HTTP handlers (WebWorker pattern)
  services/                Business logic layer
  repositories/            Data access (interfaces + PostgreSQL/memory implementations)
  workflow/                Core workflow engine (graph, nodes, edges, execution)
  packages/                Function package registry
  messaging/               Actor message types
  dtos/                    Data transfer objects
pkg/                       Public libraries (workflow types, transport, uuid, http, store)
tests/
  e2e/                     End-to-end test suites
  functional/              Contract tests (PostgreSQL)
deploy/helm/fuse/          Helm chart for Kubernetes
deploy/laravel-cloud/      Laravel Cloud runbook
examples/workflows/        Example workflow schemas
```

## Contributing

We're looking for developers. Start with [#111](https://github.com/open-source-cloud/fuse/issues/111), the [roadmap](docs/ROADMAP.md) and issues labelled [`help wanted`](https://github.com/open-source-cloud/fuse/issues?q=is%3Aissue+is%3Aopen+label%3A%22help+wanted%22) or [`good first issue`](https://github.com/open-source-cloud/fuse/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22). See [docs/CONTRIBUTE.md](docs/CONTRIBUTE.md) for guidelines.

Quality gate before every commit:

```bash
make lint && make build && make test
```

## License

Copyright 2026 [Uranus Technologies](https://uranus.com.br)

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE) for details.

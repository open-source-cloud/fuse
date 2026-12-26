<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/brand/fuse-logo-dark.svg">
    <img alt="Fuse" src="docs/images/brand/fuse-logo-light.svg" width="280">
  </picture>
</p>

<p align="center">
  <strong>The open-source workflow engine that keeps track of every step.</strong>
</p>

<p align="center">
  <a href="https://docs.uranus.com.br/fuse/">Documentation</a> ·
  <a href="https://docs.uranus.com.br/fuse/quickstart/">Quickstart</a> ·
  <a href="examples/workflows">Examples</a> ·
  <a href="docs/ROADMAP.md">Roadmap</a>
</p>

<p align="center">
  <a href="https://github.com/open-source-cloud/fuse/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/open-source-cloud/fuse/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/open-source-cloud/fuse/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/open-source-cloud/fuse"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-Apache_2.0-blue.svg"></a>
</p>

You describe a process as a list of steps in JSON. Fuse runs the steps in order or in parallel,
tries again when one fails, waits for a person when you need an approval, and records what went in
and out of each one. With a database, it picks up where it stopped after a restart.

People, other systems and AI agents all drive it through the same HTTP API.

Fuse is in beta until version 1.0. You can test it and run it today, and
[Versions](docs/VERSIONS.md) says what can still change.

## Quick start

Install Fuse on macOS or Linux and start the engine:

```bash
curl -fsSL https://docs.uranus.com.br/install.sh | sh
fuse server
```

Run the first line again to update. [Install](docs/INSTALL.md) has the options, or use Docker instead:

```bash
docker run --rm -p 9090:9090 uranustechnologies/fuse
```

In another terminal, save a workflow with two steps. The first rolls a die and the second receives
the number:

```bash
curl -X PUT http://localhost:9090/v1/schemas/dice \
  -H "Content-Type: application/json" \
  -d '{
    "id": "dice",
    "name": "Roll a die",
    "nodes": [
      { "id": "roll", "function": "fuse/pkg/logic/rand" },
      { "id": "total", "function": "fuse/pkg/logic/sum" }
    ],
    "edges": [
      {
        "id": "roll-to-total",
        "from": "roll",
        "to": "total",
        "input": [{ "source": "flow", "variable": "roll.rand", "mapTo": "values" }]
      }
    ]
  }'
```

Run it:

```bash
curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{ "schemaID": "dice", "input": { "min": 1, "max": 6 } }'
```

The answer has a `workflowId`. Use it to see what each step received and returned:

```bash
curl http://localhost:9090/v1/workflows/<workflowId>/trace
```

This setup keeps everything in memory, so it is gone when you stop the engine. To keep your data,
connect a database: see [Docker](https://docs.uranus.com.br/fuse/deploy/docker/).

## What you can build with it

- **Processes with decisions**: conditions, parallel steps, loops, retries, timeouts and workflows
  inside workflows.
- **Approvals**: ask someone by e-mail or WhatsApp and wait up to 30 days for the answer.
- **AI steps**: chat, agents with tools, and data extraction, from the provider you choose.
- **Work with files and data**: PDF, OCR, Excel, SQL, SFTP, Google Drive, cloud storage and
  Brazilian invoices.
- **Make videos, audio and images**: put clips, narration, music and captions together, and turn animated pages into video.
- **Automatic starts**: by schedule, webhook, queue, e-mail or event.

## Documentation

Everything is at **[docs.uranus.com.br](https://docs.uranus.com.br/fuse/)**, in English and Portuguese.

| To | Read |
| --- | --- |
| Understand how Fuse works inside | [Architecture](https://docs.uranus.com.br/fuse/architecture/) |
| Write a workflow | [Workflow guide](https://docs.uranus.com.br/fuse/guides/workflows/) |
| Describe your data and map SQL rows to it | [Data models](docs/DATA-MODELS.md) |
| Keep rows in a table of your database and query them over HTTP or GraphQL | [Data tables](docs/DATA-TABLES.md) |
| Keep workflows in Git and publish them with a merge | [Workflows in Git](docs/WORKFLOWS-IN-GIT.md) |
| Ask a person something and go on when they answer | [Wait for an answer](docs/WAITING-FOR-ANSWERS.md) |
| Run steps in your own program, also behind a firewall | [Workers](docs/WORKERS.md) |
| Call it from your code | [HTTP API](docs/API.md), [Go SDK](https://docs.uranus.com.br/fuse/guides/go-sdk/) and [JavaScript SDK](https://github.com/open-source-cloud/fuse-sdk-js) |
| Connect Claude or another AI agent | [Agents and MCP](https://docs.uranus.com.br/fuse/agents/) |
| Put it in production | [AWS, Google Cloud, Azure or DigitalOcean](docs/deploy/README.md), [Kubernetes](docs/DEPLOYMENT.md), [Docker](https://docs.uranus.com.br/fuse/deploy/docker/) or [Laravel Cloud](deploy/laravel-cloud/README.md) |
| Use the `fuse` command | [Command line](docs/CLI.md) |
| Know what happens when a server or the database fails | [What Fuse guarantees](docs/GUARANTEES.md) |
| See how many workflows a replica can run | [Capacity](docs/CAPACITY.md) |
| Run it from source | [Local setup](docs/SETUP.md) |
| Know what changes between versions, and what comes before 1.0 | [Versions](docs/VERSIONS.md) |

## Contributing

We are looking for contributors. Start with [#111](https://github.com/open-source-cloud/fuse/issues/111)
or a [good first issue](https://github.com/open-source-cloud/fuse/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22),
and read the [contributing guide](docs/CONTRIBUTE.md).

Fuse was created by Gustavo Bertoi and Daniel Alves, and is maintained by
[Uranus Technologies](https://uranus.com.br). It is free to use under the [Apache 2.0 license](LICENSE).

# FUSE roadmap

Last updated: December 2026.

FUSE is the open-source (Apache-2.0) engine: graph execution, durable journal, AI nodes and
the HTTP API. It is meant to be operated through its API, by people, by other systems and by
AI agents. Hosted products are built separately and drive the engine through that same public
API; they are not part of this repository.

The previous roadmap has shipped, except for one bug ([#89](https://github.com/open-source-cloud/fuse/issues/89)). The next step is running FUSE in production and
fixing what that shows. New packages are the ones that real processes need first.

The phases below are in order. Each one ends with an exit criterion instead of a date, and
the next one starts when it is met. To help, see
[#111](https://github.com/open-source-cloud/fuse/issues/111).

## Phase 1: reliable

- [x] Run the end-to-end tests on `main` even when the Docker cache cannot be saved
      ([#175](https://github.com/open-source-cloud/fuse/pull/175)).
- [ ] Run the end-to-end tests on MySQL too. Today they run on PostgreSQL only, and MySQL is
      covered by the repository tests.
- [ ] Confirm that workflows no longer get stuck in "untriggered", and remove the retry that
      hides it in the end-to-end tests
      ([#89](https://github.com/open-source-cloud/fuse/issues/89)).
- [ ] Answer with a clear error when a schema does not exist, instead of a `500` or a run that
      never starts ([#171](https://github.com/open-source-cloud/fuse/issues/171), [#172](https://github.com/open-source-cloud/fuse/issues/172)).
- [x] Stop an idle engine from keeping the database busy ([#170](https://github.com/open-source-cloud/fuse/issues/170)).
- [ ] Delete finished executions after a configurable retention period.
- [ ] Measure and publish how many workflows one and two replicas can run.

Exit criterion: 14 days on staging without a stuck execution.

## Phase 2: in real use

- [ ] Run a real business process in production, from start to finish.
- [x] A ready-made approval step: [`fuse/pkg/approval/request`](packages/approval.md) asks people by
      e-mail or WhatsApp and waits for the answer.
- [ ] An endpoint that returns the ID of the awakeable a workflow waits on
      ([#173](https://github.com/open-source-cloud/fuse/issues/173)).
- [ ] A ready-made approval step. A workflow can already wait on an awakeable, but no endpoint
      returns the ID needed to answer it ([#173](https://github.com/open-source-cloud/fuse/issues/173)).
- [ ] Move the AI package to [adk-go](https://github.com/google/adk-go), in place of our own
      provider layer and agent loop. This replaces the choice made in
      [ADR-0006](adr/0006-llm-provider-abstraction-and-multi-provider-strategy.md).
- [ ] Better classification and extraction, and a decision step that can use models made for
      deciding.
- [ ] Packages for the work that real processes do:
  - read PDF files and scanned pages (OCR);
  - generate PDF, Word, Excel, CSV and PowerPoint files;
  - work on lists and objects: merge, map, filter, transform;
  - move and store files;
  - run commands on a remote machine over SSH;
  - read Brazilian electronic invoices (NF-e) from XML.
- [ ] Notify someone when a workflow fails.
- [ ] A spending limit for AI nodes
      ([ADR-0029](adr/0029-llm-cost-and-usage-tracking-and-budgets.md)).
- [ ] Validate a workflow schema without saving it.

Exit criterion: 30 days in production without a lost execution.

## Phase 3: version 1.0

- [ ] A written compatibility policy for the `/v1` API and the workflow schema.
- [ ] Guides and ready-made workflow templates, based on what ran in phase 2.
- [ ] A changelog for each release.
- [ ] More issues that a new contributor can pick up.

Exit criterion: someone outside the project runs FUSE using only the documentation.

## Phase 4: long-running agents

This phase starts only if a real use needs it. adk-go already has sessions, memory and
sub-agents, so we will review the decisions below once the AI package runs on it.

- [ ] Agents that call slow tools without blocking
      ([ADR-0027](adr/0027-async-tool-invocation-sub-execution-channel.md)).
- [ ] Agents that choose the next step, within limits
      ([ADR-0026](adr/0026-agent-as-orchestrator-mode.md)).
- [ ] Memory across executions
      ([ADR-0028](adr/0028-agent-prompt-context-and-memory-model.md)).

## Not planned for now

- **Visual editor, accounts and billing.** These belong to products built on top of the engine.
- **Packages beyond the phase 2 list.** We add one when a real workflow needs it.
  Contributions are welcome.
- **Remote node protocol** ([#110](https://github.com/open-source-cloud/fuse/issues/110)). A
  package can already run in its own service over HTTP
  ([ADR-0037](adr/0037-package-workers-over-http.md)).
- **gRPC.** The HTTP API and the Go SDK cover current needs
  ([ADR-0038](adr/0038-go-sdk-over-the-http-api.md)).

## Shipped in 2026

- Deployment on Laravel Cloud, on any container runtime and on Kubernetes with the Helm chart.
- More than one replica, with signals delivered to the replica that runs the workflow
  ([#103](https://github.com/open-source-cloud/fuse/issues/103)).
- API keys ([#104](https://github.com/open-source-cloud/fuse/issues/104)), an MCP server
  ([#105](https://github.com/open-source-cloud/fuse/issues/105)) and a Go SDK (`pkg/fuse`).
- `ai/classify`, `ai/extract` and `ai/transform`
  ([#106](https://github.com/open-source-cloud/fuse/issues/106)).
- MySQL as a second database, next to PostgreSQL.
- Packages for browser automation, spreadsheets, PDF, OCR, SQL, e-mail, WhatsApp, Telegram, MCP,
- Packages for browser automation, spreadsheets, documents, SQL, e-mail, WhatsApp, Telegram, MCP,
  BrasilAPI, AWS, GCP and Azure, plus packages generated from OpenAPI documents.
- Queue, e-mail and webhook triggers.

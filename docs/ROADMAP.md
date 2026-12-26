# FUSE roadmap

Last updated: December 2026.

FUSE is the open-source (Apache-2.0) engine: graph execution, durable journal, AI nodes and
the HTTP API. It is meant to be operated through its API, by people, by other systems and by
AI agents. Hosted products are built separately and drive the engine through that same public
API; they are not part of this repository.

The previous roadmap has shipped. The next step is running FUSE in production and
fixing what that shows. New packages are the ones that real processes need first.

The phases below are in order. Each one ends with an exit criterion instead of a date, and
the next one starts when it is met. To help, see
[#111](https://github.com/open-source-cloud/fuse/issues/111).

## Phase 1: reliable

- [x] Run the end-to-end tests on `main` even when the Docker cache cannot be saved
      ([#175](https://github.com/open-source-cloud/fuse/pull/175)).
- [x] Run the end-to-end tests on MySQL too ([ADR-0062](adr/0062-e2e-on-mysql-and-cloud-emulators.md)).
- [x] Confirm that workflows no longer get stuck in "untriggered", and remove the retry that
      hides it in the end-to-end tests
      ([#89](https://github.com/open-source-cloud/fuse/issues/89)).
- [x] Answer with a clear error when a schema does not exist, instead of a `500` or a run that
      never starts ([#171](https://github.com/open-source-cloud/fuse/issues/171), [#172](https://github.com/open-source-cloud/fuse/issues/172)).
- [x] Stop an idle engine from keeping the database busy ([#170](https://github.com/open-source-cloud/fuse/issues/170)).
- [x] Delete finished executions after a configurable retention period ([ADR-0056](adr/0056-execution-retention.md)).
- [x] Delete stored payloads that no execution points at ([ADR-0019](adr/0019-object-store-payload-externalization.md)).
- [x] Measure and publish how many workflows one and two replicas can run ([Capacity](CAPACITY.md)).

Exit criterion: 14 days on staging without a stuck execution.

## Phase 2: in real use

- [ ] Run a real business process in production, from start to finish.
- [x] A ready-made approval step: [`fuse/pkg/approval/request`](packages/approval.md) asks people by
      e-mail or WhatsApp and waits for the answer.
- [x] An endpoint that returns the ID of the awakeable a workflow waits on
      ([#173](https://github.com/open-source-cloud/fuse/issues/173)).
- [x] Move the AI package to [adk-go](https://github.com/google/adk-go), in place of our own
      provider layer and agent loop. This replaces the choice made in
      [ADR-0006](adr/0006-llm-provider-abstraction-and-multi-provider-strategy.md).
- [x] Better classification and extraction, and a decision step that can use models made for
      deciding.
- [x] Packages for the work that real processes do:
  - read PDF files and scanned pages (OCR);
  - generate PDF, Word, Excel, CSV and PowerPoint files;
  - work on lists and objects: merge, map, filter, transform;
  - move and store files;
  - run commands on a remote machine over SSH;
  - read Brazilian electronic invoices (NF-e) from XML.
- [x] [Notify someone when a workflow fails](FAILURE-NOTICES.md), by e-mail, Telegram, WhatsApp or
      webhook.
- [x] A spending limit for AI nodes
      ([ADR-0058](adr/0058-ai-spending-limits.md)).
- [x] Validate a workflow schema without saving it
      ([ADR-0059](adr/0059-schema-validation-without-saving.md)).
- [x] [Undo the finished steps](UNDO.md) when a workflow fails or is cancelled
      ([ADR-0095](adr/0095-undo-steps-of-a-failed-execution.md)).

Exit criterion: 30 days in production without a lost execution.

## Phase 3: version 1.0

Until then every version is beta. [Versions](VERSIONS.md) says what that means and how a version is made.

- [ ] A written compatibility policy for the `/v1` API and the workflow schema.
- [ ] Guides and ready-made workflow templates, based on what ran in phase 2.
- [ ] A changelog for each release.
- [ ] More issues that a new contributor can pick up.

Exit criterion: someone outside the project runs FUSE using only the documentation.

## Phase 4: long-running agents

Built on the sessions, memory and sub-agents of adk-go.

- [x] Agents that survive a restart without repeating an action
      ([ADR-0070](adr/0070-agent-runs-survive-a-restart.md)).
- [x] Agents that call slow tools without blocking
      ([ADR-0071](adr/0071-the-engine-runs-the-slow-tools-of-an-agent.md)).
- [x] An API to chat with agents, with conversations that continue
      ([ADR-0072](adr/0072-chat-with-agents.md)).
- [x] Agents that ask other agents
      ([ADR-0073](adr/0073-agents-ask-other-agents.md)).
- [x] Agents that choose the next step, within limits
      ([ADR-0026](adr/0026-agent-as-orchestrator-mode.md)).
- [x] Agents that remember a person across conversations
      ([ADR-0074](adr/0074-memory-across-conversations.md)).

## Not planned for now

- **Visual editor, accounts and billing.** These belong to products built on top of the engine.
- **Packages beyond the phase 2 list.** We add one when a real workflow needs it.
  Contributions are welcome.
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
- Workers behind a firewall that ask the engine for their steps
  ([#110](https://github.com/open-source-cloud/fuse/issues/110),
  [ADR-0097](adr/0097-workers-that-take-their-steps.md)).
- Packages for browser automation, spreadsheets, documents, PDF, OCR, media, SQL, e-mail, WhatsApp, Telegram, MCP,
  BrasilAPI, AWS, GCP and Azure, plus packages generated from OpenAPI documents.
- Agent2Agent (A2A): workflows call outside agents, and can be published as agents
  ([ADR-0063](adr/0063-agent2agent-protocol.md)).
- Queue, e-mail and webhook triggers, and workflows that start when another one ends.

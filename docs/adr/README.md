# Architecture Decision Records

This directory holds FUSE's Architecture Decision Records (ADRs): short documents
that capture a significant architectural choice, the context that forced it, the
options considered, and the consequences.

We use the [MADR 3.0](https://adr.github.io/madr/) format. Start a new ADR by
copying [`template.md`](template.md).

## Process

- **When to write one.** Any decision that is costly to reverse, shapes the
  architecture, or that a future contributor would otherwise have to reverse-engineer
  from the code: a new subsystem, a cross-cutting pattern, a dependency/framework
  choice, a public contract, a data-model or persistence decision.
- **Numbering.** Zero-padded, monotonically increasing: `NNNN-kebab-title.md`
  (`0001`, `0002`, …). Numbers are never reused.
- **Status lifecycle.** `Proposed` → `Accepted` → (`Deprecated` | `Superseded`).
  A `Proposed` ADR records a decision we intend to make or have not finalized.
- **Immutability.** Once an ADR is `Accepted`, treat it as immutable. To change a
  decision, write a **new** ADR and mark the old one `Superseded by ADR-XXXX`
  (and link forward from the old one). Fixing typos/links is fine.
- **Diagrams.** Author diagrams in Mermaid to match the existing convention in
  [`../images/`](../images) (dark theme via an `%%{init}%%` header).

## Index

| #    | Title                                                                                   | Status   | Date       |
| ---- | --------------------------------------------------------------------------------------- | -------- | ---------- |
| 0001 | [Record architecture decisions using MADR](0001-record-architecture-decisions-using-madr.md) | Accepted | 2026-06-01 |
| 0002 | [Ergo actor model for workflow execution](0002-ergo-actor-model-for-workflow-execution.md)   | Accepted | 2026-06-01 |
| 0003 | [In-memory repositories by default, Postgres optional](0003-in-memory-repositories-by-default.md) | Accepted | 2026-06-01 |
| 0004 | [Multi-trigger workflow initiation](0004-multi-trigger-workflow-initiation.md)               | Accepted | 2026-06-01 |
| 0005 | [AI agents as workflow nodes; phased roadmap](0005-ai-agents-as-workflow-nodes-phased-roadmap.md) | Accepted | 2026-06-01 |
| 0006 | [LLM provider abstraction & multi-provider strategy](0006-llm-provider-abstraction-and-multi-provider-strategy.md) | Superseded by [0047](0047-adk-go-for-models-and-agents.md) | 2026-06-01 |
| 0007 | [Agent reasoning loop & tools-from-functions](0007-agent-reasoning-loop-and-tools-from-functions.md) | Accepted | 2026-06-01 |
| 0008 | [Settings, environments & secrets management](0008-settings-environments-and-secrets-management.md) | Superseded by [0031](0031-settings-secrets-and-environments.md) | 2026-06-01 |
| 0009 | [Portable AI agent guidance in `.agents/`](0009-portable-ai-agent-guidance.md)         | Accepted | 2026-06-01 |
| 0010 | [Durable execution via an append-only journal](0010-durable-execution-journal-and-replay.md) | Accepted | 2026-06-01 |
| 0011 | [Thread model for fork/join and ForEach](0011-threading-model-and-foreach.md)            | Accepted | 2026-06-01 |
| 0012 | [Configurable merge strategies at join nodes](0012-join-merge-strategies.md)             | Accepted | 2026-06-01 |
| 0013 | [Workflow schema model and edge-based input mapping](0013-workflow-schema-model-and-input-mapping.md) | Accepted | 2026-06-01 |
| 0014 | [Immutable schema versioning with active-version pointer](0014-schema-versioning-and-rollback.md) | Accepted | 2026-06-01 |
| 0015 | [Conditional edge routing with expr-lang](0015-conditional-routing-with-expr-lang.md)    | Accepted | 2026-06-01 |
| 0016 | [Multi-scope concurrency control and rate limiting](0016-concurrency-and-rate-limiting.md) | Accepted | 2026-06-01 |
| 0017 | [Idempotent triggering via CheckAndSet with TTL](0017-idempotency-check-and-set.md)      | Accepted | 2026-06-01 |
| 0018 | [High availability: claims, clustering, schema replication](0018-high-availability-and-clustering.md) | Accepted | 2026-06-01 |
| 0019 | [Externalize large payloads to a pluggable object store](0019-object-store-payload-externalization.md) | Accepted | 2026-06-01 |
| 0020 | [Observability: metrics, tracing, execution traces](0020-observability-metrics-tracing-execution-traces.md) | Accepted | 2026-06-01 |
| 0021 | [Deployment and delivery architecture (CI/CD, Docker, Helm)](0021-deployment-and-delivery-architecture.md) | Accepted | 2026-06-01 |
| 0022 | [Retry and error-handling model](0022-retry-and-error-handling-model.md)                 | Accepted | 2026-06-01 |
| 0023 | [Timeout enforcement via actor timers](0023-timeout-enforcement-model.md)                | Accepted | 2026-06-01 |
| 0024 | [Function packages: registry with declarative metadata](0024-package-registry-and-function-metadata.md) | Accepted | 2026-06-01 |
| 0025 | [Browser automation & web-scraping package](0025-browser-automation-and-web-scraping-package.md) | Accepted | 2026-06-01 |
| 0026 | [Agent-as-orchestrator mode](0026-agent-as-orchestrator-mode.md)                       | Accepted | 2026-06-02 |
| 0027 | [Async tool invocation via a sub-execution channel](0027-async-tool-invocation-sub-execution-channel.md) | Superseded by 0071 | 2026-06-02 |
| 0028 | [Agent prompt/context & conversation-memory model](0028-agent-prompt-context-and-memory-model.md) | Accepted | 2026-06-02 |
| 0029 | [LLM cost & token-usage tracking and budgets](0029-llm-cost-and-usage-tracking-and-budgets.md) | Accepted | 2026-06-02 |
| 0030 | [Structured/JSON output enforcement for ai nodes](0030-structured-output-enforcement.md) | Accepted | 2026-06-02 |
| 0031 | [Settings, secrets & environments: a SecretStore seam](0031-settings-secrets-and-environments.md) | Accepted | 2026-06-02 |
| 0032 | [Sub-workflow composition: child workflows as first-class instances](0032-sub-workflow-composition.md) | Accepted | 2026-06-03 |
| 0033 | [Dependency injection & app composition with uber-go/fx](0033-dependency-injection-and-app-composition.md) | Accepted | 2026-06-03 |
| 0034 | [API keys for the HTTP API](0034-api-keys-for-the-http-api.md) | Accepted | 2026-12-15 |
| 0035 | [Cross-replica signal delivery through a Postgres queue](0035-cross-replica-signal-delivery.md) | Accepted | 2026-12-15 |
| 0036 | [MCP server as a thin layer over the HTTP API](0036-mcp-server-over-the-http-api.md) | Accepted | 2026-12-15 |
| 0037 | [Package workers over HTTP](0037-package-workers-over-http.md) | Accepted | 2026-12-15 |
| 0038 | [Go SDK over the HTTP API, no gRPC for now](0038-go-sdk-over-the-http-api.md) | Accepted | 2026-12-17 |
| 0039 | [Packages generated from OpenAPI, run by a "rest" transport](0039-openapi-packages-with-rest-transport.md) | Accepted | 2026-12-17 |
| 0040 | [MySQL as a second durable persistence driver](0040-mysql-persistence-driver.md) | Accepted | 2026-12-17 |
| 0041 | [Queue and pub/sub triggers](0041-queue-triggers.md) | Accepted | 2026-12-18 |
| 0042 | [Agent tool credentials bound on the node](0042-agent-tool-credentials-bound-on-the-node.md) | Accepted | 2026-12-20 |
| 0043 | [Rules for outgoing SSH connections](0043-outgoing-ssh-connections.md) | Accepted | 2026-12-23 |
| 0044 | [Remote commands over SSH, off by default](0044-remote-commands-over-ssh.md) | Accepted | 2026-12-23 |
| 0045 | [PDF in a WebAssembly sandbox, OCR by command line and API](0045-pdf-and-ocr.md) | Accepted | 2026-12-23 |
| 0046 | [Human approval by secret link](0046-human-approval.md) | Accepted | 2026-12-23 |
| 0047 | [adk-go for models and agents](0047-adk-go-for-models-and-agents.md) | Accepted | 2026-12-23 |
| 0048 | [Decision models through OpenRouter](0048-decision-models.md) | Accepted | 2026-12-23 |
| 0049 | [Fiscal notes are read by code, and a model only points at fields](0049-fiscal-notes-read-by-code.md) | Accepted | 2026-12-23 |
| 0050 | [A deterministic data package, with bounded expr-lang expressions](0050-deterministic-data-package.md) | Accepted | 2026-12-23 |
| 0051 | [An idle engine stops polling the database](0051-idle-engine-stops-polling-the-database.md) | Accepted | 2026-12-23 |
| 0052 | [Documents from Markdown, with our own Word and PowerPoint writers](0052-documents-from-markdown.md) | Accepted | 2026-12-23 |
| 0053 | [Alpine for the runtime image](0053-alpine-runtime-image.md) | Accepted | 2026-12-24 |
| 0054 | [Cloudflare packages over its REST API](0054-cloudflare-over-its-rest-api.md) | Accepted | 2026-12-24 |
| 0055 | [Cloudflare Browser Run without a worker](0055-cloudflare-browser-run-package.md) | Accepted | 2026-12-24 |
| 0056 | [Ended executions are deleted after a retention period](0056-execution-retention.md) | Accepted | 2026-12-24 |
| 0057 | [Failure notices sent by the engine](0057-failure-notices.md) | Accepted | 2026-12-24 |
| 0058 | [Spending limits for AI nodes](0058-ai-spending-limits.md) | Accepted | 2026-12-24 |
| 0059 | [Schema validation with errors and warnings, without saving](0059-schema-validation-without-saving.md) | Accepted | 2026-12-24 |
| 0060 | [Data models as versioned JSON Schemas](0060-data-models.md) | Accepted | 2026-12-24 |
| 0062 | [E2E tests on MySQL and cloud packages against emulators](0062-e2e-on-mysql-and-cloud-emulators.md) | Accepted | 2026-12-24 |
| 0063 | [Agent2Agent: call outside agents, and publish workflows as agents](0063-agent2agent-protocol.md) | Accepted | 2026-12-24 |
| 0064 | [Inputs of the wrong type fail the node](0064-inputs-of-the-wrong-type-fail-the-node.md) | Accepted | 2026-12-24 |
| 0065 | [Node discovery is optional and only carries notices](0065-node-discovery-is-optional-and-only-carries-notices.md) | Accepted | 2026-12-24 |
| 0066 | [Fewer waits on the object store](0066-fewer-waits-on-the-object-store.md) | Accepted | 2026-12-24 |
| 0070 | [Agent runs survive a restart](0070-agent-runs-survive-a-restart.md) | Accepted | 2026-12-24 |
| 0071 | [The engine runs the slow tools of an agent](0071-the-engine-runs-the-slow-tools-of-an-agent.md) | Accepted | 2026-12-24 |
| 0072 | [Chat with agents](0072-chat-with-agents.md) | Accepted | 2026-12-24 |
| 0073 | [Agents ask other agents](0073-agents-ask-other-agents.md) | Accepted | 2026-12-24 |
| 0074 | [Memory across conversations](0074-memory-across-conversations.md) | Accepted | 2026-12-24 |
| 0080 | [A replay is a new execution that starts with saved results](0080-replay-past-executions.md) | Accepted | 2026-12-24 |
| 0081 | [The state of a schedule lives in the database](0081-schedule-state-in-the-database.md) | Accepted | 2026-12-24 |
| 0082 | [Typed workflows, webhooks as APIs and synchronous results](0082-typed-workflows-and-synchronous-results.md) | Accepted | 2026-12-24 |
| 0083 | [Test sets for AI steps](0083-test-sets-for-ai-steps.md) | Accepted | 2026-12-24 |
| 0084 | [Concurrency limits of workflows across replicas](0084-concurrency-limits-across-replicas.md) | Accepted | 2026-12-24 |
| 0086 | [Tables from data models, and rows saved by key](0086-tables-from-data-models.md) | Accepted | 2026-12-24 |
| 0087 | [Query data tables with POST and the HTTP QUERY method](0087-query-data-tables.md) | Accepted | 2026-12-24 |
| 0088 | [Read data tables with GraphQL](0088-graphql-over-data-tables.md) | Accepted | 2026-12-24 |
| 0090 | [Large sets of rows pass between nodes as files](0090-rows-passed-between-nodes-as-files.md) | Accepted | 2026-12-24 |
| 0091 | [Data frame steps and statistics over files of rows](0091-data-frames-and-statistics.md) | Accepted | 2026-12-25 |
| 0092 | [Functions that answer business questions](0092-functions-that-answer-business-questions.md) | Accepted | 2026-12-25 |
| 0093 | [Workflows are turned off and deleted by a mark, checked where a run starts](0093-turn-off-and-delete-workflows.md) | Accepted | 2026-12-25 |
| 0094 | [Priority in the queue and debounce of repeated events](0094-queue-priority-and-debounce.md) | Accepted | 2026-12-25 |
| 0095 | [Undo the steps of a failed execution](0095-undo-steps-of-a-failed-execution.md) | Accepted | 2026-12-25 |
| 0096 | [Publish workflows from files with diff and apply](0096-publish-workflows-from-files.md) | Accepted | 2026-12-25 |
| 0097 | [Workers that take their steps](0097-workers-that-take-their-steps.md) | Accepted | 2026-12-25 |
| 0098 | [Run metadata to find runs by business values](0098-run-metadata.md) | Accepted | 2026-12-25 |
| 0099 | [Signed notices when a run ends](0099-run-end-notices.md) | Accepted | 2026-12-25 |
| 0100 | [What AI nodes spent, always recorded and shown by the API](0100-ai-spend-report.md) | Accepted | 2026-12-25 |
| 0101 | [Saved servers and their keys in the command line](0101-saved-servers-and-keys-in-the-command-line.md) | Accepted | 2026-12-25 |
| 0102 | [Small payloads in the database row](0102-small-payloads-in-the-database.md) | Accepted | 2026-12-25 |
| 0103 | [One commit for the writes of several runs](0103-shared-commits.md) | Proposed | 2026-12-25 |
| 0104 | [More replicas until the database is full, then more databases](0104-how-throughput-grows.md) | Proposed | 2026-12-25 |
| 0105 | [No step starts before what came before it is stored](0105-no-step-before-the-commit.md) | Proposed | 2026-12-25 |
| 0106 | [A key for each step, the same when it runs again](0106-step-keys.md) | Proposed | 2026-12-25 |
| 0107 | [Resend packages over its REST API](0107-resend-over-its-rest-api.md) | Proposed | 2026-12-25 |
| 0108 | [Media editing with the FFmpeg program](0108-media-editing-with-ffmpeg.md) | Proposed | 2026-12-26 |
| 0109 | [Wait for an answer by a key](0109-wait-for-an-answer-by-key.md) | Proposed | 2026-12-26 |
| 0110 | [Workflow builders in the SDKs, with literal names from the engine](0110-workflow-builders-in-the-sdks.md) | Proposed | 2026-12-26 |
| 0111 | [Animated pages as video](0111-animated-pages-as-video.md) | Proposed | 2026-12-26 |
| 0112 | [Agents write workflows](0112-agents-write-workflows.md) | Proposed | 2026-12-26 |
| 0113 | [Workflows that follow others, and a start step](0113-workflows-that-follow-others.md) | Accepted | 2026-12-26 |
| 0114 | [Media work on another machine](0114-media-work-on-another-machine.md) | Accepted | 2026-12-26 |
| 0115 | [Agents find their tools](0115-agents-find-their-tools.md) | Proposed | 2026-12-27 |
| 0116 | [Accounts of an agent, and a question before it acts](0116-accounts-and-questions-of-an-agent.md) | Proposed | 2026-12-27 |
| 0117 | [The journal of an old execution moves to the object store](0117-journal-archive.md) | Accepted | 2026-12-29 |

### Proposed backlog (not yet implemented)

ADRs **0026–0030** are a cohesive **agent-capabilities** series for the next phase of the AI agent
([ADR-0005](0005-ai-agents-as-workflow-nodes-phased-roadmap.md)) — orchestrator mode (0026), async
tool invocation (0027), prompt/context & memory (0028), cost/usage tracking & budgets (0029), and
structured-output enforcement (0030). The leaf capabilities shipped first: **0028**
(context policy), **0029** Phase A (usage visibility), and **0030** (structured output) are
`Accepted`. The larger orchestrator (0026) and async-tools (0027) pair shipped with the
long-running agents (0070 to 0074). **0025** (browser-automation
package) is an independent, parallel stream, not part of that series; its Phase 1 shipped as a
worker (0037). When an ADR is implemented its
status moves to `Accepted` and its "More Information" records what shipped (as 0031 does).

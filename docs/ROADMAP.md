# FUSE roadmap

Last updated: December 2026.

FUSE is the open-source (Apache-2.0) engine: graph execution, durable journal, AI nodes and
the HTTP API. It is meant to be operated through its API, by people, by other systems and by
AI agents. Hosted products (for example Uranus Cloud, from Uranus Technologies) are built
separately and drive the engine through that same public API; they are not part of this
repository.

FUSE runs anywhere: on any machine, in any container runtime and on any Kubernetes cluster
(Helm chart included). Laravel Cloud is the first managed platform we target.

Stages are listed in the order we plan to work on them. Each one links to its tracking
issues; everything labelled `help wanted` is open for contributors (see #111).

## 1. Run on Laravel Cloud

The engine deploys on [Laravel Cloud](https://cloud.laravel.com) as a Go app with Postgres
(#102, runbook in [`deploy/laravel-cloud/README.md`](../deploy/laravel-cloud/README.md)).

- [x] Listen on IPv6, honor `PORT` and `DATABASE_URL`, build script for Swagger + binary.
- [ ] Deliver async results and awakeable signals to the owning replica, so the app can run
      more than one replica (#103).
- [ ] Root-cause the flaky "untriggered" HA e2e failures (#89).

## 2. API keys, API and MCP

- [ ] API keys to authenticate every `/v1` route (#104).
- [x] MCP server so AI agents can list, upsert, trigger and inspect workflows (#105).

## 3. AI nodes in core

AI stays in the open-source core and grows toward data work, on top of `ai/structured`.

- [x] `ai/classify` (#115).
- [x] `ai/extract`, `ai/transform`, batch processing via `foreach`, and
      per-customer LLM keys through credentials (#106).

## 4. More modules and tools for AI

- [x] Browser automation with Playwright as a separate worker ([ADR-0025](adr/0025-browser-automation-and-web-scraping-package.md), [ADR-0037](adr/0037-package-workers-over-http.md), #107).
- [ ] Other modules proposed by the community.

## Engine correctness

Ongoing, alongside the stages above:

- [x] Memory graph repository no longer lets a schema edit rewrite an in-flight run.
- [ ] Propagate the node span context to function code (#108).
- [ ] Resume a pending synchronous sub-workflow without spawning a second child (#109).

## Parked

- Remote node protocol for external workers in any language (#110). The draft spec is kept on
  the `feat/b-01-remote-node-protocol-spec` branch.

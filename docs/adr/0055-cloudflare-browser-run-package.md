# 0055. Cloudflare Browser Run without a worker

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Browser automation runs in a worker with Chromium (ADR-0025, ADR-0037). That is one more service to
host, and some platforms that run the engine cannot run it. Cloudflare Browser Run hosts browsers
and has an HTTP API that opens pages and runs Playwright code. How should Fuse use it?

## Decision Drivers

- A workflow that needs a page now and then should not need a browser service that is always on.
- The engine image stays free of browsers and of the Playwright driver.
- Workflows written for the browser worker should move with little change.

## Considered Options

- Only connect the browser worker to Browser Run, through the Chrome DevTools Protocol.
- A package in the engine that calls the HTTP API.
- Both.

## Decision Outcome

**Both.** The worker accepts a remote browser (see the update in ADR-0025), and the engine has the
package `fuse/pkg/cloudflare/browser`, which needs no worker.

- `run` takes the same steps as the worker. The engine writes them as JSON into a fixed Playwright
  script and sends it to the API, so a step is data and never code.
- `script` runs Playwright code that the workflow author wrote. It runs at Cloudflare, not in the
  engine.
- The other functions follow the API's own calls (content, Markdown, links, PDF, crawl and others).
  The usual fields are inputs, and `options` takes any other, so a new field does not need a release.
- A script leaves its browser open. The engine closes it after each call, and asks for the shortest
  idle time in case that fails.
- `accountId` and `apiToken` come from a credential. The API address is fixed. No function is an
  agent tool, because each takes the token as input.

### Consequences

- Good: pages, screenshots, PDFs and step lists work on any host that runs the engine.
- Good: the browser is charged by use, and nothing runs between calls.
- Bad: the step runner exists twice, in Go for the worker and in JavaScript for `run`. A test runs
  the JavaScript in a local Chromium to keep both the same.
- Bad: Cloudflare marks this traffic as a bot and does not promise a country. Sites that refuse
  either need the worker on a network they accept.

# 0054. Cloudflare packages over its REST API

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

Cloudflare has about 40 developer products and an API of about 2,600 addresses. Workflows need the
ones that hold data, run models, serve media or manage a site. The aws, gcp and azure packages
([cloud.md](../packages/cloud.md)) use each provider's official Go SDK. How should FUSE reach
Cloudflare, and how should the functions be grouped?

## Decision Drivers

- One credential for every product.
- A new product should cost a few lines, not a new dependency.
- A product without a package must still be usable.
- A value from a workflow must never send the token to another host.

## Considered Options

- **A small REST client, with one package per product**
- **The official Go SDK, `cloudflare-go`**
- **Importing Cloudflare's OpenAPI file as a REST package**

## Decision Outcome

Chosen option: **a small REST client, with one package per product**, because nearly every function is
one JSON call, and the products share one address, one token and one answer format.

- Each function is declared as data: method, path, inputs and where each output is in the answer.
  Code is only written for the few that differ, such as a file upload.
- Package ids are `fuse/pkg/cloudflare/<product>`. Inputs are `accountId` and `apiToken` everywhere.
- R2 is the exception. It reuses the S3 code of the aws package, because only the S3 API signs URLs.
  The S3 keys come from the same API token, in the way Cloudflare documents.
- `fuse/pkg/cloudflare/api/request` calls any address of the API, for products without a package.
- Hosts are fixed in code. Inputs fill one escaped path segment, and a value that could change the
  address is refused.

### Consequences

- Good: one credential, no new dependency, and a declaration is short enough to check by eye.
- Good: the declarations can be compared with Cloudflare's OpenAPI file.
- Bad: we follow API changes ourselves. An SDK upgrade would bring some of them.
- Bad: no function here can be an agent tool, because each one takes a token as input.

## Pros and Cons of the Options

### The official Go SDK

- Good: typed, and generated from the API.
- Bad: one very large module for a few dozen calls, and still one wrapper per function.
- Bad: it does not cover the services outside the main API: Turnstile checks, Pipelines and K2
  ingestion, Basin SQL.

### Importing the OpenAPI file

- Good: every address at once.
- Bad: thousands of functions with Cloudflare's own field names, and no file handling.

## More Information

Usage: [docs/packages/cloudflare.md](../packages/cloudflare.md). Files move by object store key
([ADR-0019](0019-object-store-payload-externalization.md)) and credentials come from
[ADR-0031](0031-settings-secrets-and-environments.md).

# 0107. Resend packages over its REST API

- Status: Proposed
- Date: 2026-12-25
- Deciders: FUSE maintainers

## Context and Problem Statement

The [email package](../packages/email.md) can send one message through Resend. Workflows also need templates,
batches, contacts, broadcasts, domains and incoming mail, and Resend tells what happened to a message through
webhooks. How should FUSE reach the rest of Resend, and what happens with the secrets that Resend creates?

## Decision Drivers

- A step that runs again must not send twice, where Resend allows it.
- A secret must never be in the output of a step, because outputs are stored with the run.
- A new function should cost a few lines.

## Considered Options

- **A small REST client, with one package per resource**, as for Cloudflare ([ADR-0054](0054-cloudflare-over-its-rest-api.md))
- **The official Go SDK, `resend-go`**
- **More functions in the email package**

## Decision Outcome

Chosen option: **a small REST client, with one package per resource**, because nearly every function is one JSON call
with the same key and the same answers.

- Functions are declared as data. The code that reads inputs and fills addresses moved from the Cloudflare
  packages to `apikit`, and both use it.
- Calls for which Resend takes a key send the key of the step ([ADR-0106](0106-step-keys.md)).
- `templates/save` and `contacts/save` create or change, so a workflow can run them again.
- `broadcasts/create` only makes a draft. Resend can also send in that call, but takes no key for it, and a step that runs
  again would write to the whole list twice.
- `api-keys/create` and `webhooks/create` save the secret in a credential and return its id. If that fails, they delete
  what they created.
- Webhooks get the signature type `svix`. The id of the workflow comes from the id of the message, so a message that is
  sent again starts nothing. This serves every sender that uses Svix or Standard Webhooks.

### Consequences

- Good: one key, no new dependency, and declarations that can be compared with Resend's OpenAPI file.
- Good: a workflow can set up a webhook or a key, and nobody sees the secret.
- Bad: we follow API changes ourselves.
- Bad: two ways to send through Resend. The `resend` driver of the email package stays, for workflows that may
  change provider.
- Bad: a `create` that Resend takes no key for can still happen twice.

## Pros and Cons of the Options

### The official Go SDK

- Good: typed.
- Bad: one wrapper per function all the same, and a new dependency.

### More functions in the email package

- Good: one place for e-mail.
- Bad: that package works with any provider, and contacts or broadcasts exist only in some.

## More Information

- Usage: [docs/packages/resend.md](../packages/resend.md)
- `internal/packages/functions/resend`, `internal/packages/functions/apikit`, `internal/handlers/webhook_verify.go`
- [Resend's API](https://resend.com/docs/api-reference/introduction), [Svix signatures](https://docs.svix.com/receiving/verifying-payloads/how-manual)

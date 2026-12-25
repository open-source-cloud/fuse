# 0106. A key for each step, the same when it runs again

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A step can run twice. When a replica stops after a step paid a bill and before the result is stored, nobody
knows if it was paid, and the step runs again. No engine can avoid this alone: the payment and the
history are in two systems. Many services solve their half: they take a key with each request, and do the
work for a key once. How does a workflow get such a key?

The execution id of a step was almost it. It stayed the same after an error and a restart, but not when
somebody retried a failed step by hand, nor for the items of a loop that was interrupted. And no function
sent it.

## Decision Drivers

- It should work for people who never heard of the problem.
- Two different payments must never have the same key: the second would not be made.
- A run in progress during an upgrade keeps its keys.

## Considered Options

- Leave it to the author of each workflow.
- A key made from the input of the step.
- A key for each step of a run, sent by the functions of Fuse.

## Decision Outcome

Chosen option: **a key for each step of a run, sent by default**.

- The key is the execution id, for all but these. The step of a loop item gets one made from the loop, the place
  of the item and the step. A step retried by hand keeps the key of the one that failed.
- A step that a workflow reaches twice, as in a cycle, has one key for each time. A replay is a new run and has new keys.
- Each quick call of a tool by an AI agent has its own key, because one agent step may pay two bills.
- `http/request` and the functions made from an OpenAPI document send it as `Idempotency-Key` with `POST` and `PATCH`.
  The input `idempotencyHeader` changes the name or turns it off. A header that the node or the API
  document gives wins.
- E-mail through Resend sends the same header. SMTP and Cloudflare get it as the `Message-ID`.
- FIFO queues of SQS and SNS get it as the deduplication id, and Service Bus as the message id.
- Workers get it as `stepKey`. Functions in Go find it in `ExecutionInfo.StepKey`.

### Consequences

- Good: with a service that knows the header, a step that runs twice does its work once, and the author does nothing.
- Bad: a service may also remember a failure for a key. A retry then gets the same failure until the service
  forgets the key. A replay, or turning the header off, sends a new request.
- Bad: services forget keys, often after 24 hours. A step that is retried later does its work again.
- Bad: an agent that starts over, as in an interrupted loop item, may choose other calls, and those have other keys.
- Neutral: services without such a key get nothing from it. [What Fuse guarantees](../GUARANTEES.md) says what to do there.

## Pros and Cons of the Options

### A key made from the input

- Good: it needs no state.
- Bad: two equal payments in one run, such as two coffees, would be one.
- Bad: an input with the time in it changes on each try.

## More Information

- `internal/workflow/step_keys.go`, `internal/packages/transport/idempotency.go`
- [Stripe](https://docs.stripe.com/api/idempotent_requests), [Mercado Pago](https://www.mercadopago.com.br/developers/en/news/2023/01/04/Idempotency-key-usage-will-be-mandatory)
  and [Resend](https://resend.com/docs/dashboard/emails/idempotency-keys) on their keys

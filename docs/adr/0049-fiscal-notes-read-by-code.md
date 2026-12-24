# 0049. Fiscal notes are read by code, and a model only points at fields

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Workflows need the data of Brazilian fiscal notes. NF-e, NFC-e and the national NFS-e have one published
layout each, and many cities follow ABRASF for NFS-e. Other cities have layouts of their own. How should
Fuse read all of them, and where does a model help?

## Decision Drivers

- A wrong amount or tax id becomes a wrong payment or a wrong tax return.
- Notes have personal data and business data that should not leave the engine without need.
- There are too many city layouts to write a reader for each.

## Considered Options

- Give the XML to a model and ask for the fields.
- Read known layouts by code and refuse the others.
- Read known layouts by code. For the others, a model says where each field is, and code reads it.

## Decision Outcome

Chosen option: **code reads every value, and a model only finds fields in unknown layouts.** The model sees
element names and the shape of values, not the values. It answers with paths. Code reads the text at each
path and checks it. The paths are in the output, so a person can check them once and use them again without a
model.

### Consequences

- Good: an amount or a tax id in the output always exists in the file.
- Good: known layouts cost nothing and work without a model.
- Good: no taxpayer data goes to a model provider.
- Bad: the model can still point at the wrong field of the right kind, so new layouts need a person's check.
- Bad: one mapping per known layout must follow changes in the official schemas.
- Neutral: signatures are not verified, and the tax authority is not asked.

## Pros and Cons of the Options

### A model reads the XML

- Good: least code.
- Bad: a digit can change and nothing would notice. Costs tokens for every note.

### Known layouts only

- Good: no model at all.
- Bad: leaves out cities with their own layout.

### Code reads, a model points (chosen)

- Good: covers both, and keeps values exact.
- Bad: needs a value that is present as text in one element.

## More Information

- Code: `internal/packages/functions/fiscal`. Usage: [fiscal.md](../packages/fiscal.md).
- The model call uses [ADR-0047](0047-adk-go-for-models-and-agents.md) and
  [ADR-0030](0030-structured-output-enforcement.md).

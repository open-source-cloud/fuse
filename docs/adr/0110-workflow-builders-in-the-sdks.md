# 0110. Workflow builders in the SDKs, with literal names from the engine

- Status: Proposed
- Date: 2026-12-26
- Deciders: Gustavo Bertoi

## Context and Problem Statement

A workflow is a JSON document. Who writes it by hand learns the edges and the input mappings first, and finds
out about a wrong function name when saving it. The SDKs should let people write workflows in their own language,
with the help of their editor. JavaScript comes first, then PHP and Python. How do the three stay alike, and
where do they get the names and the types of more than 400 functions?

## Decision Drivers

- The document stays the only format: `fuse diff`, `fuse apply`, the canvas and the API do not change.
- A person who knows one SDK can read the code of another.
- The editor completes the names, and a type checker finds the mistakes.
- A small change in the code gives a small diff.

## Considered Options

- **Constants and enums** for the packages, such as `Email.Send`. More to import and to learn, and a second name for everything.
- **One class or method for each function**, such as `flow.email.send()`. Large packages, and a new function needs a new SDK.
- **Literal names**, such as `'fuse/pkg/email/send'`, with types for the checker.

## Decision Outcome

Chosen option: **literal names**. The types cost nothing when the program runs, and the text is the same as in the document.

### Names and types

- A script in each SDK writes the types from `GET /v1/packages` of one released version, and the SDK says which one.
- Fixed values are in the metadata as a validation, `in=GET,PUT`, which `ParameterSchema.OneOf` writes. This decision adds them to the
  packages of the engine. They describe and do not check: each function still checks its own input.
- JavaScript uses template and string literal types, Python `Literal` with `TypedDict` and `overload`, and PHP the literal types of
  PHPStan and Psalm in annotations.
- The packages of the user are typed by their own definitions. A function that the types do not know has a separate call without types.

### The shape of a builder

| Concept | JavaScript | What it writes |
| --- | --- | --- |
| Workflow | `workflow({ id, name, input }, (flow, input) => ...)` | The document. The first node, `start`, has the input |
| Step | `flow.run(id, function, input, options)` | A node, and an edge from what came before |
| Condition | `flow.if(id, expression, values, { then, else })` | `logic/if` and an edge for each path |
| Parallel | `flow.parallel(...)` | An edge to the first step of each path |
| Loop | `flow.forEach(id, items, each, options)` | `system/foreach` and its two edges |
| Error | `onError` in the options | An edge with `onError` |
| Undo | `flow.undo(id, function, input)` | `undo` in the node |
| End | `flow.end()` | Nothing follows this path |
| No types | `flow.runUntyped(...)` | The same as a step |

PHP and Python use the same words, written as each language does: `for_each` in Python, a `with` block where a
callback is not natural.

### Rules that all builders follow

- The author names each node. The edges get their ids from them, as `find->mail` and `large.then->book`. Nothing is numbered, so a new step does not
  change the others.
- A step returns references to its output fields. A reference is a value of the run: it can be a whole input or an item of a list, and it
  is an error inside a text or an object, because the engine does not replace it there.
- Where paths meet, each edge has the whole input of the step, and the merge strategy is `first`. The step then gets the same
  input from any path.
- A builder refuses what cannot run: a repeated id, a step after the end of its path, a reference to a step that
  does not run before, parallel paths or another loop inside a loop.
- Secrets and credentials are only named. A builder never takes their value.
- The result is a plain value, to save through the client or to write to a file.

The three SDKs are tested against a real engine, which must accept each example without a warning.

### Consequences

- Good: a wrong name, a missing input and a value such as `ascending` are found while typing.
- Good: the same metadata can help the canvas and the MCP server later.
- Bad: the list of values in the metadata and the check in the function can differ. A test compares each default with its list.
- Bad: values that a function also accepts, such as `postgresql` for `postgres`, are errors for the type checker.
- Bad: each release of the engine with new functions needs new types in each SDK. Until then, people use the call without types.

## More Information

The first builder is in the [JavaScript SDK](https://github.com/open-source-cloud/fuse-sdk-js). Related: ADR-0037 and ADR-0097 (how the
engine reaches the functions of a user).

# 0050. A deterministic data package, with bounded expr-lang expressions

- Status: Accepted
- Date: 2026-12-23
- Deciders: FUSE maintainers

## Context and Problem Statement

Workflows read lists from spreadsheets, SQL and APIs, and need to change them before the next node:
rename fields, filter rows, match two lists, add up by group. FUSE had `ai/transform`, which costs a
model call and can vary, and the join strategies of
[ADR-0012](0012-join-merge-strategies.md), which only combine branches. Which functions should
cover this, and what evaluates the expressions they take?

Expressions can come from workflow input, and a model writes them when these functions are agent
tools ([ADR-0007](0007-agent-reasoning-loop-and-tools-from-functions.md)). They must be treated as
untrusted code that runs in the engine's process.

## Decision Drivers

- Common work (join, group, convert) should need no code.
- An expression must not reach the host, and must not take the engine down through time or memory.
- One expression language in FUSE, not two.
- Maintained dependencies with a license that fits Apache-2.0.

## Considered Options

- **Named functions, plus expr-lang where a rule is needed**
- **One jq node, with gojq**
- **One JSONata node, with gnata or jsonata-go**
- **CEL, with cel-go**
- **A dataframe library, gota or dataframe-go**

## Decision Outcome

Chosen option: **named functions, plus expr-lang where a rule is needed**. The package
`fuse/pkg/data` has 13 functions. Ten take only settings. `map`, `filter` and `transform` take
expr-lang expressions, the language of edge conditions
([ADR-0015](0015-conditional-routing-with-expr-lang.md)).

Expressions run under these limits (`internal/packages/functions/data/expression.go`):

- The environment holds only the node's data.
- Code length and syntax tree size are capped before compiling.
- expr's memory budget caps what one evaluation creates. This needs expr 1.18, which also counts
  the text that expressions create, so expr goes from 1.17.8 to 1.18.2.
- expr has no time limit. The body of every loop is wrapped, through expr's patch hook, in a call
  that checks the node's 30 second deadline.
- Results are measured as they will be stored, where a list referenced twice counts twice. The same
  budget covers `join` and `explode`, which can multiply rows.

The list functions are written on the standard library, `x/text` for sorting text with accents and
`math/big` for exact decimal sums. The items are `map[string]any`, so generic helpers such as
`samber/lo` would save little.

### Consequences

- Good: most data work needs no expression and no model.
- Good: one expression language to learn, and one to keep safe.
- Good: the expr upgrade also gives edge conditions and `logic/if` the text memory budget.
- Bad: expr checks time only between loop passes. One built-in call over a very large list runs to
  its end, which the input limits keep finite.
- Bad: a reshaping that jq writes in one line may take two nodes.
- Good: edge conditions, event filters and `logic/if` use the same wrapper, with a limit of 5
  seconds (`internal/condition`, added on 2026-12-24).

## Pros and Cons of the Options

### Named functions plus expr-lang

- Good: MIT, active, already a dependency, has a memory budget and a patch hook.
- Bad: no time limit of its own.

### gojq

- Good: MIT, active, powerful for reshaping, stops on a context deadline.
- Bad: no memory limit. In a test, `[range(100000000)]` reached 815 MiB before a 3 second deadline
  stopped it, which is enough to kill a small instance.
- Bad: a second language, hard to read for people who do not know jq.

### JSONata

- Good: known from other automation tools, made for reshaping JSON.
- Bad: the Go ports are young (gnata, 0.6) or rarely released (jsonata-go of Blues in 2021, the fork
  of xiatechs in 2024). A second language.

### cel-go

- Good: Apache-2.0, made for untrusted expressions, with a cost limit.
- Bad: strict number types. JSON numbers are doubles, so `item.quantity * 2` fails and must be
  written `2.0`. A second language.

### Dataframe libraries

- Good: joins and grouping are built in.
- Bad: gota is archived, and dataframe-go had its last version in 2021. Both want typed columns, and
  workflow data is nested JSON.

## More Information

- Code: `internal/packages/functions/data`. Docs: [`docs/packages/data.md`](../packages/data.md).
- Related: [ADR-0012](0012-join-merge-strategies.md),
  [ADR-0015](0015-conditional-routing-with-expr-lang.md).

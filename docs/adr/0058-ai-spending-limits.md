# 0058. Spending limits for AI nodes

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

[ADR-0029](0029-llm-cost-and-usage-tracking-and-budgets.md) made token usage visible and left limits for
later, because they need prices and a scope. An agent loop, a large `foreach` or a trigger that fires too
often can spend a lot before anyone looks. How does an operator or an author cap that?

Since ADR-0029 the models moved to adk-go ([ADR-0047](0047-adk-go-for-models-and-agents.md)), decision
models came in through OpenRouter ([ADR-0048](0048-decision-models.md)), and OpenRouter reports the cost
of each call in its response.

## Decision Drivers

- A limit must hold for every node that calls a model, also for functions written later.
- It must hold with several replicas and after a restart.
- A limit that cannot count must not pretend to work.
- Nothing changes for who sets no limit.

## Considered Options

- Count in memory, like the limits of [ADR-0016](0016-concurrency-and-rate-limiting.md).
- Count in the database, checked before each call.
- Reserve the highest possible cost of each call before it starts.

## Decision Outcome

Chosen option: **count in the database, checked before each call.**

- **Scopes.** The engine has limits per run, day and month (`LLM_SPEND_LIMIT_*`), and a workflow has its
  own (`spendLimit` in the schema). All that are set apply. Days and months are in UTC.
- **Where.** `internal/spend` wraps the provider registry, below the AI functions. The engine puts the run
  in the context of each node, so agent tools that call a model count for the same run.
- **Cost.** The cost the provider reports, which today is OpenRouter's. Otherwise tokens times the price in
  `LLM_PRICES`. There is no price table in the code, because it would age without anyone noticing. Ollama
  is free unless a price is set.
- **Unknown price.** While a limit applies, a model without a price is refused before the call, and the
  error names the entry to add. Without a limit it runs as before.
- **At the limit.** The next call fails with `AI spending limit reached`, and the node fails like at
  `maxIterations`. The node's `onError` edges and fallback models still work, and a free model can go on.
- **Overshoot.** A call that started is not cut. So a limit can be passed by the cost of the calls in
  progress when it is reached: one call in a sequence, or as many as run at once.
- **Failures.** When the spent amount cannot be read the call is refused. When a cost cannot be recorded,
  or the provider does not report usage, the node fails.

### Consequences

- Good: one check covers chat, agents, data functions, decisions and fiscal notes.
- Good: retries of a run and other replicas count toward the same limit.
- Bad: each model call costs one more read and one more write while a limit applies.
- Bad: a call that times out or breaks on the network may be billed by the provider and is not counted.
- Bad: with `LLM_PRICES`, cached prompt tokens count at the full price, so the total can be above the bill.
  Price tiers by prompt size are not covered. Writes to Anthropic's cache, off by default, cost more than
  the prompt price, so there the total can be below the bill.
- Neutral: only calls made while a limit applies are recorded (changed by
  [ADR-0100](0100-ai-spend-report.md): all are). A limit set in the middle of the month
  starts from what was recorded until then.
- Neutral: a sub-workflow is a run of its own. Day and month limits cover both.
- Neutral: with the memory driver the counts are per process and end with it.

## Pros and Cons of the Options

### Count in memory

- Good: no database work.
- Bad: each replica would have its own limit, and a restart would reset the month.

### Count in the database (chosen)

- Good: one count for all replicas.
- Bad: calls that run at the same time do not see each other's cost until they end.

### Reserve the highest possible cost

- Good: the limit could not be passed.
- Bad: needs prices and a maximum answer size for every model, and would refuse calls that fit.

## More Information

- Code: `internal/spend`, `internal/llm/receipt.go`, `internal/repositories/spend.go`.
- Usage: [AI-DATA.md](../AI-DATA.md#spending-limits).
- Not included: limits per environment, and external metering (option C of ADR-0029).

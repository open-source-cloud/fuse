# 0094. Priority in the queue and debounce of repeated events

- Status: Proposed
- Date: 2026-12-25
- Deciders: Gustavo Bertoi

## Context and Problem Statement

[ADR-0084](0084-concurrency-limits-across-replicas.md) gave the executions over a limit one queue in
the database, first in, first out. Two things are missing. Work that matters more cannot pass work
that can wait. And a source that sends the same event many times, such as an order saved ten times in
a minute, starts ten executions when only the last one is useful.

## Decision Drivers

- Both hold with several replicas and survive a restart.
- An execution with a low priority must not wait forever.
- An accepted event is never lost without a trace.
- No new service, and nothing to pay for workflows that use neither.

## Considered Options

For the priority:

- Move the place in the queue by the priority, as time.
- Order by priority first, then by arrival.
- One queue per priority, with a share for each.

For the debounce:

- Save each event as an execution, run the latest and cancel the others.
- Join the events before saving, and answer them all with the same execution.
- Keep the timer in the memory of a replica.

## Decision Outcome

Chosen options: **move the place in the queue** and **save each event, run the latest**.

### Priority

- `concurrency.priority` is an expression over the trigger input that gives a number from -1000 to
  1000. One point is worth one minute of waiting. The slot stores `turn_at`, the time of arrival
  minus the priority in minutes, and the queue of a key is ordered by it.
- An execution of priority 10 passes those that arrived up to 10 minutes before it, and no others.
  So the wait of a low priority is limited, and no job has to raise priorities over time.
- An expression that fails, or does not give a number, counts as 0, with a warning in the log.

### Debounce

- `debounce` has a `wait`, an optional `key` and an optional `maxWait`. An event opens a window for its
  key. Each later one moves the end of the window to `wait` from then, at most to `maxWait` after the
  first.
- Every event is saved as an execution, with its own id and input. The latest one waits and runs with
  its own input. The others end as `cancelled`, and `joinedInto` names the one that ran. Which is the
  latest comes from the order in which they were saved, not from the clocks of the replicas.
- `debounce_windows` has a row per window, with a unique key that allows one open window per schema and
  key value. `debounce_events` has a row per execution. A window belongs to no replica: the queue
  actor of any of them closes it, and claims and starts its execution.
- The limit of simultaneous runs comes after the debounce. Only what is left asks for a slot.
- Schemas in which every execution has to run cannot have a debounce: chat, A2A, a cron trigger, and a
  webhook that replies with the result. It does not apply to sub-workflows and replays.

### Consequences

- Good: a burst runs once, whatever replica each event reaches.
- Good: each event stays visible, and idempotency keys and the redelivery of queues work as before.
- Bad: a burst of a thousand events saves a thousand executions. The debounce saves the work of the
  steps, not of the arrival.
- Bad: an execution that was joined counts as `cancelled` in lists, metrics and events.
- Bad: with HA enabled, each replica asks for open windows once per `CONCURRENCY_POLL_INTERVAL` while
  it is not idle, because another replica may have opened one.
- Bad: if a replica dies in the instant between saving an event and joining it, the event joins after
  `HA_LEASE_TIMEOUT`. If its window closed by then, it opens a new one and also runs.
- Neutral: a window closes up to one poll interval late.

## Pros and Cons of the Options

### Order by priority first

- Good: easy to explain.
- Bad: a steady flow of important work keeps the rest waiting forever.

### One queue per priority

- Good: each priority has a sure share.
- Bad: shares to choose and tune, and a fixed list of priorities.

### Join before saving

- Good: a burst saves one execution.
- Bad: queue, e-mail and Pub/Sub triggers recognize a repeated message by its execution. Without one,
  a message that arrives twice counts as a new event, and what was joined leaves no trace.

### A timer in memory

- Good: no tables, and no delay to close the window.
- Bad: a restart loses the events, and each replica joins only its own.

## More Information

- Code: `internal/workflow/debounce.go`, `internal/workflow/concurrency_key.go`,
  `internal/repositories/debounce.go` and `slot.go` with their MySQL and PostgreSQL versions,
  `internal/actors/workflow_debounce.go`, `internal/actors/concurrency_queue.go`.
- Usage: [priority](../API.md#limit-simultaneous-runs) and [debounce](../API.md#join-repeated-events).

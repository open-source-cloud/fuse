# 0081. The state of a schedule lives in the database

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

A cron trigger was a timer in the memory of each replica. When it fired, the replicas raced for an
idempotency key and one of them started the workflow. Nothing recorded what ran. So a schedule could not
be paused, a run missed during a deploy or an outage was lost without a trace, a past period had to be
started by hand, and a run could not know which day it was for.

## Decision Drivers

- Each time of the schedule runs once with any number of replicas, also when one of them dies halfway.
- A late run gets the time it stands for.
- Schemas that are saved today behave as before.
- An idle engine does not poll the database
  ([ADR-0051](0051-idle-engine-stops-polling-the-database.md)).
- PostgreSQL and MySQL, without JSON columns.

## Considered Options

- **A. A cursor per schedule in the database, moved with a compare-and-set** (chosen).
- **B. Keep the timers and add a table with a pause flag.** Missed runs stay unknown, because nobody
  knows up to which time the schedule was handled.
- **C. One replica is elected to run the schedules.** It needs an election, and a takeover that has to
  answer the same question: what did the last one already start?

## Decision Outcome

Chosen: **A.** `schedules` has one row for each schema with a cron trigger. Its cursor is the time up to
which everything was handled. A replica that finds times after the cursor decides what to do with them,
and in one transaction moves the cursor and stores the runs. The update names the old cursor and
requires that the schedule is not paused, so one replica wins and the others read the new state.

**Starting.** The id of the workflow is derived from the schema, the time and the backfill. The replica
that moved the cursor saves the workflow with its input and then sends its start. Storing the run and
saving the workflow are two steps, so a replica can stop between them. A run whose workflow is not
saved after one minute is saved again under the same id. The database refuses an id that exists, and
a replica that is refused sends no start, also when the workflow has ended. Once saved, the recovery and
the claim sweep start the workflow ([ADR-0018](0018-high-availability-and-clustering.md)).

**Missed runs.** A time that is over one minute late was missed. `catchUp` decides between nothing, the
latest and all of them. They become a backfill, the same mechanism that runs a period someone asked for
and what a paused schedule missed.

**Backfills.** `schedule_backfills` has its own cursor. At most `concurrency` runs are open, and times
that ran are left out. One backfill of a schema runs at a time, so two of them never start the same time.

**Overlap.** `allow`, `skip`, `wait` and `cancel` look only at runs the schedule started on time. A
backfill is not held up by today's run, and does not hold it up.

**The time in the input.** `{{schedule.date}}` and `{{schedule.time}}` in `cron.input` become the time the
run stands for. The input of existing schemas does not change. A backfill of a schedule that does not use
them is refused, since its runs would all do the same.

**Polling.** Each replica keeps the cursors in memory and sleeps until the next time, at most 30 seconds.
It looks every 2 seconds while something waits, starts or is part of a backfill. An idle engine uses only
what it has in memory until a time comes.

**Upgrade.** The first replica with this version starts each schedule at that moment. It still claims
the idempotency key that earlier versions use, so replicas of both versions can run side by side.

### Consequences

- Good: pause, catch-up and backfills work with several replicas and survive restarts.
- Good: a run started by a schedule can be told from the others, with the time it stands for.
- Good: `@every` schedules keep their pace. Before, each replica counted from its own start, and more than
  one run per minute was dropped.
- Bad: a schedule needs the database to start a run. Before, only the start of the workflow did.
- Bad: with the memory driver the state is lost at a restart, as everything else.
- Neutral: when a deleted execution takes its run with it
  ([ADR-0056](0056-execution-retention.md)), a backfill of that time runs it again.

## More Information

`internal/schedule` has the rules, `internal/actors/cron_engine.go` applies them and
`internal/services/schedule_service.go` serves the API. The guide is
[Cron triggers](../triggers/schedule.md). Every database passes the tests in
`internal/repositories/repotest/schedules.go`.

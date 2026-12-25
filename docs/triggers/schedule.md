# Cron triggers

A schema with a `cron` trigger starts on a schedule. You can pause the schedule, run what was missed
while the engine was down, run a past period, and choose what happens when the previous run is still
going. The design is in [ADR-0081](../adr/0081-schedule-state-in-the-database.md).

```json
"triggerConfig": {
  "type": "cron",
  "cron": {
    "expression": "0 6 * * *",
    "timezone": "America/Sao_Paulo",
    "input": { "date": "{{schedule.date}}" },
    "environment": "production",
    "overlap": "wait",
    "catchUp": "all"
  }
}
```

## Fields

| Field | Meaning |
| --- | --- |
| `expression` | Five cron fields (`0 6 * * *`), or `@daily`, `@hourly`, `@every 90s` |
| `timezone` | Timezone of the expression and of the dates (default: the one of the server) |
| `input` | Input of the trigger node. It can hold the placeholders below |
| `environment` | Secret and credential environment for the runs |
| `overlap` | What to do when the previous run is still going: `allow` (default), `skip`, `wait` or `cancel` |
| `catchUp` | What to run after the engine was down: `none` (default), `last` or `all` |
| `catchUpWindow` | How far back `catchUp` looks (default `168h`, at most `8760h`) |

A schema that is saved, changed or loses its trigger takes effect within 30 seconds, on every replica.

## The time a run stands for

A run can start later than its time: after an outage, or weeks later when you run a past period. So a
workflow that works on a date should take it from the schedule, and not from the clock:

| Placeholder | Value |
| --- | --- |
| `{{schedule.date}}` | `2026-12-24`, in the timezone of the schedule |
| `{{schedule.time}}` | `2026-12-24T06:00:00-03:00` |

They work anywhere inside `cron.input`, also inside a longer text. Any other `{{schedule...}}` name is
refused when the schema is saved.

## When the previous run is still going

| `overlap` | The new run |
| --- | --- |
| `allow` | Starts beside the previous one |
| `skip` | Never starts. It is listed as `skipped` |
| `wait` | Starts after the previous one ends. At most 100 runs wait, the ones after that are skipped |
| `cancel` | Starts, and the previous one is cancelled |

Only runs that the schedule started on time count. Runs of a past period, and workflows started by
hand, do not. To limit all of them together use the schema's `concurrency.limit`.

## When the engine was down

A run that is more than one minute late was missed. With `catchUp: "last"` the latest missed run
starts, with `all` every one of them, one at a time and oldest first. With `none` they stay out and the
engine logs a warning.

## Pause and resume

```bash
curl -X POST http://localhost:9090/v1/schemas/daily-download/schedule/pause \
  -d '{"reason": "The source is under maintenance"}'

curl -X POST http://localhost:9090/v1/schemas/daily-download/schedule/resume \
  -d '{"runMissed": true}'
```

A paused schedule starts nothing. Runs in progress go on, and runs that wait stay waiting. Resume
starts from now on. With `runMissed` it also runs the times that passed meanwhile, oldest first.

A pause holds only the schedule. To stop everything that starts the workflow,
[turn it off](../API.md#turn-a-workflow-off-and-on). The times that pass while it is off are not run
later, also with `catchUp`.

## Run a past period

```bash
curl -X POST http://localhost:9090/v1/schemas/daily-download/schedule/backfills \
  -d '{"from": "2026-12-01", "to": "2026-12-23"}'
```

| Field | Meaning |
| --- | --- |
| `from`, `to` | Dates in the timezone of the schedule, or times in RFC3339 format. Both are part of the period. Without `to` it is the day, or the time, of `from` |
| `concurrency` | Runs open at once (default 1, at most 50) |
| `rerun` | Also run the times that already ran |

- There is one run for each time of the schedule in the period, at most 10,000, oldest first.
- Times that already ran are left out. The ones that failed or were cancelled run again.
- The input must use `{{schedule.date}}` or `{{schedule.time}}`, or every run would do the same work. The
  same goes for `runMissed`.
- A period runs also while the schedule is paused. Two periods of one schedule run one after the other.
  This includes the ones the engine creates to catch up.
- `POST .../schedule/backfills/{backfillID}/cancel` starts no more runs. The ones that started go on.

## See what happened

- `GET /v1/schedules` lists every schedule, whether it is paused and its next runs.
- `GET /v1/schemas/{schemaID}/schedule` returns one of them.
- `GET /v1/schemas/{schemaID}/schedule/runs` lists the runs, latest first, with the time each one stands
  for and its workflow. The status is `waiting`, `starting`, `started`, `ended` or `skipped`.
- `GET /v1/schemas/{schemaID}/schedule/backfills` lists the past periods.

An AI agent connected to the [MCP server](../API.md#mcp-server) can do all of this too.

## Good to know

- Each time runs once, however many replicas there are, when they share a PostgreSQL or MySQL database.
- With `DB_DRIVER=memory` the state is lost at every restart, so nothing is caught up and a pause does
  not survive.
- A new `expression` or `timezone` starts from the moment of the change and cancels the periods in
  progress. Removing the trigger also removes the pause and the list of runs.
- When `EXECUTION_RETENTION` deletes an execution, its run goes from the list. A period that includes
  that time runs it again.
- Skipped runs are listed for about 30 days.

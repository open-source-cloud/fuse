-- ADR-0081: the state of cron triggers. A schedule belongs to a schema and goes with it. Its cursor
-- is moved with a compare-and-set, so one replica handles each slot.

CREATE TYPE schedule_run_status AS ENUM ('waiting', 'starting', 'started', 'ended', 'skipped');
CREATE TYPE schedule_backfill_origin AS ENUM ('request', 'catch-up', 'resume');
CREATE TYPE schedule_backfill_status AS ENUM ('running', 'finished', 'cancelled');

CREATE TABLE schedules (
    id            BIGSERIAL     PRIMARY KEY,
    schema_id     VARCHAR(128)  NOT NULL UNIQUE
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE,
    expression    VARCHAR(512)  NOT NULL,
    timezone      VARCHAR(64)   NOT NULL DEFAULT '',
    cursor_at     TIMESTAMPTZ   NOT NULL,
    paused_at     TIMESTAMPTZ,
    pause_reason  VARCHAR(500)  NOT NULL DEFAULT ''
);

CREATE TABLE schedule_backfills (
    id           BIGSERIAL                 PRIMARY KEY,
    backfill_id  VARCHAR(36)               NOT NULL UNIQUE,
    schema_id    VARCHAR(128)              NOT NULL
        REFERENCES schedules (schema_id) ON DELETE CASCADE,
    origin       schedule_backfill_origin  NOT NULL,
    from_at      TIMESTAMPTZ               NOT NULL,
    to_at        TIMESTAMPTZ               NOT NULL,
    cursor_at    TIMESTAMPTZ               NOT NULL,
    concurrency  SMALLINT                  NOT NULL,
    rerun        BOOLEAN                   NOT NULL,
    status       schedule_backfill_status  NOT NULL,
    created_at   TIMESTAMPTZ               NOT NULL,
    ended_at     TIMESTAMPTZ
);
CREATE INDEX idx_schedule_backfills_schema ON schedule_backfills (schema_id);
CREATE INDEX idx_schedule_backfills_status ON schedule_backfills (status);

-- workflow_id is derived from the slot, so it exists before the workflow does, and there is no
-- foreign key to workflows.
CREATE TABLE schedule_runs (
    id             BIGSERIAL            PRIMARY KEY,
    workflow_id    VARCHAR(36)          NOT NULL UNIQUE,
    schema_id      VARCHAR(128)         NOT NULL
        REFERENCES schedules (schema_id) ON DELETE CASCADE,
    scheduled_for  TIMESTAMPTZ          NOT NULL,
    backfill_id    VARCHAR(36)
        REFERENCES schedule_backfills (backfill_id) ON DELETE CASCADE,
    status         schedule_run_status  NOT NULL,
    dispatched_at  TIMESTAMPTZ
);
CREATE INDEX idx_schedule_runs_slot ON schedule_runs (schema_id, scheduled_for);
CREATE INDEX idx_schedule_runs_status ON schedule_runs (status);
CREATE INDEX idx_schedule_runs_backfill ON schedule_runs (backfill_id);

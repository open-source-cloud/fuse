-- ADR-0081: the state of cron triggers. A schedule belongs to a schema and goes with it. Its cursor
-- is moved with a compare-and-set, so one replica handles each slot. Mirrors PostgreSQL migration
-- 000026.

CREATE TABLE schedules (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id     VARCHAR(128)     NOT NULL,
    expression    VARCHAR(512)     NOT NULL,
    timezone      VARCHAR(64)      NOT NULL DEFAULT '',
    cursor_at     DATETIME(6)      NOT NULL,
    paused_at     DATETIME(6),
    pause_reason  VARCHAR(500)     NOT NULL DEFAULT '',

    CONSTRAINT uq_schedules_schema UNIQUE (schema_id),
    CONSTRAINT fk_schedule_schema FOREIGN KEY (schema_id)
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE schedule_backfills (
    id           BIGINT UNSIGNED                            NOT NULL AUTO_INCREMENT PRIMARY KEY,
    backfill_id  VARCHAR(36)                                NOT NULL,
    schema_id    VARCHAR(128)                               NOT NULL,
    origin       ENUM('request', 'catch-up', 'resume')      NOT NULL,
    from_at      DATETIME(6)                                NOT NULL,
    to_at        DATETIME(6)                                NOT NULL,
    cursor_at    DATETIME(6)                                NOT NULL,
    concurrency  SMALLINT UNSIGNED                          NOT NULL,
    rerun        BOOLEAN                                    NOT NULL,
    status       ENUM('running', 'finished', 'cancelled')   NOT NULL,
    created_at   DATETIME(6)                                NOT NULL,
    ended_at     DATETIME(6),

    CONSTRAINT uq_schedule_backfills_id UNIQUE (backfill_id),
    INDEX idx_schedule_backfills_status (status),
    CONSTRAINT fk_schedule_backfill FOREIGN KEY (schema_id)
        REFERENCES schedules (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- workflow_id is derived from the slot, so it exists before the workflow does, and there is no
-- foreign key to workflows.
CREATE TABLE schedule_runs (
    id             BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id    VARCHAR(36)      NOT NULL,
    schema_id      VARCHAR(128)     NOT NULL,
    scheduled_for  DATETIME(6)      NOT NULL,
    backfill_id    VARCHAR(36),
    status         ENUM('waiting', 'starting', 'started', 'ended', 'skipped') NOT NULL,
    dispatched_at  DATETIME(6),

    CONSTRAINT uq_schedule_runs_workflow UNIQUE (workflow_id),
    INDEX idx_schedule_runs_slot (schema_id, scheduled_for),
    INDEX idx_schedule_runs_status (status),
    CONSTRAINT fk_schedule_run FOREIGN KEY (schema_id)
        REFERENCES schedules (schema_id) ON DELETE CASCADE,
    CONSTRAINT fk_schedule_run_backfill FOREIGN KEY (backfill_id)
        REFERENCES schedule_backfills (backfill_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

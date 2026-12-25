-- ADR-0095: undo the finished steps of an execution that fails.

ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:begun';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:started';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:accepted';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:retrying';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:completed';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:failed';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'undo:skipped';

-- How each step of a trace was undone. exec_id is NULL for a step that was left as it is.
CREATE TABLE execution_trace_undos (
    id              BIGSERIAL       PRIMARY KEY,
    workflow_id     VARCHAR(36)     NOT NULL
        REFERENCES execution_traces (workflow_id) ON DELETE CASCADE,
    step_exec_id    VARCHAR(64)     NOT NULL,
    exec_id         VARCHAR(64),
    function_ref    VARCHAR(256)    NOT NULL,
    status          VARCHAR(16)     NOT NULL,
    started_at      TIMESTAMPTZ     NOT NULL,
    completed_at    TIMESTAMPTZ,
    duration        VARCHAR(32),
    input_ref       VARCHAR(512),
    output_ref      VARCHAR(512),
    attempt         INT             NOT NULL DEFAULT 0,
    error           VARCHAR(2048),

    CONSTRAINT uq_trace_undos_step UNIQUE (workflow_id, step_exec_id)
);

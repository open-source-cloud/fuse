-- ADR-0095: undo the finished steps of an execution that fails.

ALTER TABLE journal_entries
    MODIFY entry_type ENUM(
        'step:started', 'step:completed',
        'step:failed', 'step:retrying',
        'step:manual-retry', 'thread:created',
        'thread:finished', 'state:changed',
        'sleep:started', 'sleep:completed',
        'awakeable:created', 'awakeable:resolved',
        'subworkflow:started', 'subworkflow:completed',
        'foreach:started', 'foreach:iteration:started',
        'foreach:iteration:completed', 'foreach:completed',
        'replay:input', 'replay:start', 'replay:result',
        'undo:begun', 'undo:started', 'undo:accepted', 'undo:retrying',
        'undo:completed', 'undo:failed', 'undo:skipped'
    ) NOT NULL;

-- How each step of a trace was undone. exec_id is NULL for a step that was left as it is.
CREATE TABLE execution_trace_undos (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id     VARCHAR(36)     NOT NULL,
    step_exec_id    VARCHAR(64)     NOT NULL,
    exec_id         VARCHAR(64),
    function_ref    VARCHAR(256)    NOT NULL,
    status          VARCHAR(16)     NOT NULL,
    started_at      DATETIME(6)     NOT NULL,
    completed_at    DATETIME(6),
    duration        VARCHAR(32),
    input_ref       VARCHAR(512),
    output_ref      VARCHAR(512),
    attempt         INT             NOT NULL DEFAULT 0,
    error           VARCHAR(2048),

    CONSTRAINT uq_trace_undos_step UNIQUE (workflow_id, step_exec_id),
    CONSTRAINT fk_trace_undo_workflow FOREIGN KEY (workflow_id)
        REFERENCES execution_traces (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

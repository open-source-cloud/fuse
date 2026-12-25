-- ADR-0094: the order of the concurrency queue, and events that repeat joined into one execution.
-- Mirrors PostgreSQL migration 000036.

-- turn_at is when the workflow entered the queue, moved by its priority.
ALTER TABLE concurrency_slots
    ADD COLUMN turn_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6);
UPDATE concurrency_slots SET turn_at = created_at;
CREATE INDEX idx_concurrency_slots_turn ON concurrency_slots (group_id, acquired_at, turn_at);

-- A window joins the events with one key that arrive close together. workflow_id is the one that
-- runs: that of the latest event. is_open is NULL when it no longer waits, so a key has at most one
-- open window.
CREATE TABLE debounce_windows (
    id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id    VARCHAR(128)     NOT NULL,
    key_value    VARCHAR(255)     NOT NULL,
    workflow_id  VARCHAR(36)      NOT NULL,
    is_open      BOOLEAN,
    first_at     DATETIME(6)      NOT NULL,
    start_at     DATETIME(6)      NOT NULL,

    CONSTRAINT uq_debounce_windows_open UNIQUE (schema_id, key_value, is_open),
    CONSTRAINT ck_debounce_windows_open CHECK (is_open = TRUE),
    INDEX idx_debounce_windows_start (is_open, start_at),
    CONSTRAINT fk_debounce_window_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- The workflows of all events of a window, also the one that runs.
CREATE TABLE debounce_events (
    id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    window_id    BIGINT UNSIGNED  NOT NULL,
    workflow_id  VARCHAR(36)      NOT NULL,

    CONSTRAINT uq_debounce_events_workflow UNIQUE (workflow_id),
    CONSTRAINT fk_debounce_event_window FOREIGN KEY (window_id)
        REFERENCES debounce_windows (id) ON DELETE CASCADE,
    CONSTRAINT fk_debounce_event_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

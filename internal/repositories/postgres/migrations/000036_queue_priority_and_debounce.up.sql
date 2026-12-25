-- ADR-0094: the order of the concurrency queue, and events that repeat joined into one execution.

-- turn_at is when the workflow entered the queue, moved by its priority.
ALTER TABLE concurrency_slots ADD COLUMN turn_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
UPDATE concurrency_slots SET turn_at = created_at;
CREATE INDEX idx_concurrency_slots_turn ON concurrency_slots (group_id, turn_at, id) WHERE acquired_at IS NULL;

-- A window joins the events with one key that arrive close together. workflow_id is the one that
-- runs: that of the latest event. is_open is NULL when it no longer waits, so a key has at most one
-- open window.
CREATE TABLE debounce_windows (
    id           BIGSERIAL     PRIMARY KEY,
    schema_id    VARCHAR(128)  NOT NULL,
    key_value    VARCHAR(255)  NOT NULL,
    workflow_id  VARCHAR(36)   NOT NULL REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    is_open      BOOLEAN,
    first_at     TIMESTAMPTZ   NOT NULL,
    start_at     TIMESTAMPTZ   NOT NULL,

    CONSTRAINT uq_debounce_windows_open UNIQUE (schema_id, key_value, is_open),
    CONSTRAINT ck_debounce_windows_open CHECK (is_open)
);

CREATE INDEX idx_debounce_windows_start ON debounce_windows (start_at) WHERE is_open;
CREATE INDEX idx_debounce_windows_workflow ON debounce_windows (workflow_id);

-- The workflows of all events of a window, also the one that runs.
CREATE TABLE debounce_events (
    id           BIGSERIAL    PRIMARY KEY,
    window_id    BIGINT       NOT NULL REFERENCES debounce_windows (id) ON DELETE CASCADE,
    workflow_id  VARCHAR(36)  NOT NULL UNIQUE
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
);

CREATE INDEX idx_debounce_events_window ON debounce_events (window_id);

-- ADR-0084: concurrency limits of workflows, counted across all replicas. A group is one schema
-- with one key value (for example a customer). A slot row with acquired_at NULL is a workflow that
-- waits for its turn.

CREATE TABLE concurrency_groups (
    id         BIGSERIAL     PRIMARY KEY,
    schema_id  VARCHAR(128)  NOT NULL,
    key_value  VARCHAR(255)  NOT NULL,

    CONSTRAINT uq_concurrency_groups UNIQUE (schema_id, key_value)
);

CREATE TABLE concurrency_slots (
    id           BIGSERIAL    PRIMARY KEY,
    group_id     BIGINT       NOT NULL REFERENCES concurrency_groups (id),
    workflow_id  VARCHAR(36)  NOT NULL UNIQUE
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    acquired_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_concurrency_slots_group ON concurrency_slots (group_id, id);
CREATE INDEX idx_concurrency_slots_waiting ON concurrency_slots (group_id, id) WHERE acquired_at IS NULL;

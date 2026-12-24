-- ADR-0084: concurrency limits of workflows, counted across all replicas. A group is one schema
-- with one key value (for example a customer). A slot row with acquired_at NULL is a workflow that
-- waits for its turn. Mirrors PostgreSQL migration 000029.

CREATE TABLE concurrency_groups (
    id         BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id  VARCHAR(128)     NOT NULL,
    key_value  VARCHAR(255)     NOT NULL,

    CONSTRAINT uq_concurrency_groups UNIQUE (schema_id, key_value)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE concurrency_slots (
    id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    group_id     BIGINT UNSIGNED  NOT NULL,
    workflow_id  VARCHAR(36)      NOT NULL,
    acquired_at  DATETIME(6),
    created_at   DATETIME(6)      NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_concurrency_slots_workflow UNIQUE (workflow_id),
    INDEX idx_concurrency_slots_group (group_id, acquired_at),
    INDEX idx_concurrency_slots_acquired (acquired_at),
    CONSTRAINT fk_concurrency_slot_group FOREIGN KEY (group_id)
        REFERENCES concurrency_groups (id),
    CONSTRAINT fk_concurrency_slot_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

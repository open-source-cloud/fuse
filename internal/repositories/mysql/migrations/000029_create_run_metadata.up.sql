-- ADR-0098: what each run keeps, named by the runMetadata of its schema, so that lists of runs can be
-- filtered by it. Mirrors PostgreSQL migration 000039.

CREATE TABLE run_metadata (
    workflow_id  VARCHAR(36)   NOT NULL,
    name         VARCHAR(64)   NOT NULL,
    value        VARCHAR(255)  NOT NULL,

    PRIMARY KEY (workflow_id, name),
    INDEX idx_run_metadata_value (name, value, workflow_id),
    CONSTRAINT fk_run_metadata_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- ADR-0098: what each run keeps, named by the runMetadata of its schema, so that lists of runs can be
-- filtered by it.

CREATE TABLE run_metadata (
    workflow_id  VARCHAR(36)   NOT NULL
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    name         VARCHAR(64)   NOT NULL,
    value        VARCHAR(255)  NOT NULL,

    PRIMARY KEY (workflow_id, name)
);

CREATE INDEX idx_run_metadata_value ON run_metadata (name, value, workflow_id);

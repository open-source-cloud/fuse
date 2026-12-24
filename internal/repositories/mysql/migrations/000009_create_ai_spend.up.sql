-- ADR-0058: what AI nodes spent, in billionths of a US dollar. Written only while a spending limit
-- applies. Mirrors PostgreSQL migration 000019.

CREATE TABLE ai_run_spend (
    workflow_id    VARCHAR(36)  NOT NULL PRIMARY KEY,
    cost_nano_usd  BIGINT       NOT NULL,

    CONSTRAINT fk_ai_run_spend_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- No foreign key to graph_schemas: deleting a schema must not free its part of the month's limit.
CREATE TABLE ai_daily_spend (
    day            DATE          NOT NULL,
    schema_id      VARCHAR(128)  NOT NULL,
    cost_nano_usd  BIGINT        NOT NULL,

    PRIMARY KEY (day, schema_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

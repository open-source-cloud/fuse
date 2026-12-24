-- ADR-0058: what AI nodes spent, in billionths of a US dollar. Written only while a spending limit
-- applies.

CREATE TABLE ai_run_spend (
    workflow_id    VARCHAR(36)  PRIMARY KEY
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    cost_nano_usd  BIGINT       NOT NULL
);

-- No foreign key to graph_schemas: deleting a schema must not free its part of the month's limit.
CREATE TABLE ai_daily_spend (
    day            DATE          NOT NULL,
    schema_id      VARCHAR(128)  NOT NULL,
    cost_nano_usd  BIGINT        NOT NULL,

    PRIMARY KEY (day, schema_id)
);

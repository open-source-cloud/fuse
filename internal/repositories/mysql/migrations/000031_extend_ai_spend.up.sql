-- ADR-0100: what AI nodes spent is now always recorded, also without a spending limit. A call whose
-- cost is unknown is counted in unpriced_calls. Mirrors PostgreSQL migration 000041.

ALTER TABLE ai_run_spend ADD COLUMN unpriced_calls BIGINT NOT NULL DEFAULT 0;
ALTER TABLE ai_daily_spend ADD COLUMN unpriced_calls BIGINT NOT NULL DEFAULT 0;

-- The spend of each day by value of run_metadata. No foreign key to workflows: the totals of a month
-- must stay after the retention deletes its runs.
CREATE TABLE ai_daily_metadata_spend (
    day             DATE          NOT NULL,
    schema_id       VARCHAR(128)  NOT NULL,
    name            VARCHAR(64)   NOT NULL,
    value           VARCHAR(255)  NOT NULL,
    cost_nano_usd   BIGINT        NOT NULL,
    unpriced_calls  BIGINT        NOT NULL DEFAULT 0,

    PRIMARY KEY (day, schema_id, name, value),
    INDEX idx_ai_daily_metadata_spend_value (name, value, day)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

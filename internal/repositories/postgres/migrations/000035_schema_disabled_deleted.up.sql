-- ADR-0093: a schema can be turned off, and deleted without losing the versions its past executions ran
-- on.

ALTER TABLE graph_schemas
    ADD COLUMN disabled_at      TIMESTAMPTZ,
    ADD COLUMN disabled_reason  VARCHAR(500)  NOT NULL DEFAULT '',
    ADD COLUMN deleted_at       TIMESTAMPTZ;

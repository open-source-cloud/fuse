-- ADR-0093: a schema can be turned off, and deleted without losing the versions its past executions ran
-- on. Mirrors PostgreSQL migration 000035.

ALTER TABLE graph_schemas
    ADD COLUMN disabled_at      DATETIME(6),
    ADD COLUMN disabled_reason  VARCHAR(500)  NOT NULL DEFAULT '',
    ADD COLUMN deleted_at       DATETIME(6);

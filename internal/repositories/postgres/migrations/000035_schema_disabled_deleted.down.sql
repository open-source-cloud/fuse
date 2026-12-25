-- Schemas that were turned off or deleted are on again after this.
ALTER TABLE graph_schemas
    DROP COLUMN disabled_at,
    DROP COLUMN disabled_reason,
    DROP COLUMN deleted_at;

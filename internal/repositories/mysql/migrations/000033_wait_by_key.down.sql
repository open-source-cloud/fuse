ALTER TABLE awakeables
    DROP INDEX idx_awakeables_key,
    DROP COLUMN resolved_by,
    DROP COLUMN filter,
    DROP COLUMN wait_key;

DROP INDEX IF EXISTS idx_awakeables_key;
ALTER TABLE awakeables
    DROP COLUMN resolved_by,
    DROP COLUMN filter,
    DROP COLUMN wait_key;

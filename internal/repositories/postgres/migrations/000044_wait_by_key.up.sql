-- ADR-0109: a wait can have a key that the answer brings, and a filter that says which answers count.
-- resolved_by names who resolved it, so a step that runs again finds what it already did.
ALTER TABLE awakeables
    ADD COLUMN wait_key VARCHAR(255),
    ADD COLUMN filter TEXT,
    ADD COLUMN resolved_by VARCHAR(255);

CREATE INDEX idx_awakeables_key ON awakeables (wait_key, status);

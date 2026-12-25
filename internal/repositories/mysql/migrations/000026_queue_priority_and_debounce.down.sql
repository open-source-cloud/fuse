DROP TABLE debounce_events;
DROP TABLE debounce_windows;
DROP INDEX idx_concurrency_slots_turn ON concurrency_slots;
ALTER TABLE concurrency_slots DROP COLUMN turn_at;

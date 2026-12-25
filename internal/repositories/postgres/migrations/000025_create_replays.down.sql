-- PostgreSQL cannot drop a value from an enum type. The extra journal values stay and are harmless.
DROP TABLE replay_batch_items;
DROP TABLE replay_batch_kept_steps;
DROP TABLE replay_batches;
DROP TYPE replay_item_state;
DROP TYPE replay_batch_state;
DROP TABLE execution_replays;
ALTER TABLE workflows DROP COLUMN schema_version;

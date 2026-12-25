-- Room for small payloads in the row, next to the key of the ones in the object store (ADR-0102).
-- The bytes are opaque to the database: it never looks inside them.
ALTER TABLE journal_entries
    ADD COLUMN input_payload  BYTEA,
    ADD COLUMN result_payload BYTEA,
    ADD COLUMN data_payload   BYTEA;
ALTER TABLE workflows ADD COLUMN output_payload BYTEA;

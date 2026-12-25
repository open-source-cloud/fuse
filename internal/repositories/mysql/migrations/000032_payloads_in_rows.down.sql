ALTER TABLE workflows DROP COLUMN output_payload;
ALTER TABLE journal_entries
    DROP COLUMN data_payload,
    DROP COLUMN result_payload,
    DROP COLUMN input_payload;

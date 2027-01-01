-- ADR-0117: executions whose journal moved to the object store. The entries up to last_sequence are in
-- workflows/{workflow_id}/journal/archive.json.gz, and later ones, of a retry, are still rows.
CREATE TABLE journal_archives (
    id             BIGSERIAL   PRIMARY KEY,
    workflow_id    VARCHAR(36) NOT NULL UNIQUE
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    last_sequence  BIGINT      NOT NULL,
    archived_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

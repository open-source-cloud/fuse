-- ADR-0117: executions whose journal moved to the object store. The entries up to last_sequence are in
-- workflows/{workflow_id}/journal/archive.json.gz, and later ones, of a retry, are still rows.
CREATE TABLE journal_archives (
    id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id    VARCHAR(36)     NOT NULL,
    last_sequence  BIGINT UNSIGNED NOT NULL,
    archived_at    DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    UNIQUE INDEX uq_journal_archives_workflow (workflow_id),
    CONSTRAINT fk_journal_archives_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

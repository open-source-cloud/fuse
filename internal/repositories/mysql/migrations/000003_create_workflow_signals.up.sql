-- #103: durable signals (async function results, resolved awakeables) for a workflow, so they
-- reach the replica that runs it whichever replica received the HTTP request. Mirrors
-- PostgreSQL migration 000013. The payload is the encoded message the replica hands to the
-- workflow actor as is; the database never reads into it, so it is an opaque LONGBLOB.

CREATE TABLE workflow_signals (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    signal_key   VARCHAR(512)    NOT NULL,
    workflow_id  VARCHAR(64)     NOT NULL,
    kind         VARCHAR(64)     NOT NULL,
    payload      LONGBLOB        NOT NULL,
    created_at   DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    delivered_at DATETIME(6),

    CONSTRAINT uq_workflow_signals_key UNIQUE (signal_key),
    INDEX idx_workflow_signals_pending (delivered_at, id),
    INDEX idx_workflow_signals_workflow (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

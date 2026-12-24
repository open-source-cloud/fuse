-- ADR-0057: notices about failed workflows. A workflow has at most one failure here, which is what
-- keeps a second attempt or another replica from sending the same notice again. Mirrors PostgreSQL
-- migration 000017.

CREATE TABLE workflow_failures (
    workflow_id  VARCHAR(36)   NOT NULL PRIMARY KEY,
    node_id      VARCHAR(255)  NOT NULL DEFAULT '',
    error        TEXT          NOT NULL,
    failed_at    DATETIME(6)   NOT NULL,

    CONSTRAINT fk_workflow_failure FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE failure_notices (
    workflow_id      VARCHAR(36)                                      NOT NULL,
    position         SMALLINT UNSIGNED                                NOT NULL,
    channel          ENUM('email', 'telegram', 'whatsapp', 'webhook') NOT NULL,
    status           ENUM('pending', 'sent', 'failed')                NOT NULL DEFAULT 'pending',
    attempts         SMALLINT UNSIGNED                                NOT NULL DEFAULT 0,
    next_attempt_at  DATETIME(6)                                      NOT NULL,
    sent_at          DATETIME(6),
    error            VARCHAR(500)                                     NOT NULL DEFAULT '',

    PRIMARY KEY (workflow_id, position),
    INDEX idx_failure_notices_pending (status, next_attempt_at),
    CONSTRAINT fk_failure_notice FOREIGN KEY (workflow_id)
        REFERENCES workflow_failures (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

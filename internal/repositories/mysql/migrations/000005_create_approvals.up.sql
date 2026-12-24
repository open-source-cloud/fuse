-- ADR-0046: human approvals. A workflow node asks one or more people and waits for the first
-- answer. Only the SHA-256 hash of each person's link token is stored. Mirrors PostgreSQL
-- migration 000015.

CREATE TABLE approvals (
    id              BIGINT UNSIGNED   NOT NULL AUTO_INCREMENT PRIMARY KEY,
    approval_id     VARCHAR(36)       NOT NULL,
    workflow_id     VARCHAR(36)       NOT NULL,
    exec_id         VARCHAR(64)       NOT NULL,
    title           VARCHAR(200)      NOT NULL,
    message         TEXT              NOT NULL,
    language        VARCHAR(8)        NOT NULL,
    fail_on_reject  BOOLEAN           NOT NULL,
    status          ENUM('pending', 'approved', 'rejected', 'expired') NOT NULL DEFAULT 'pending',
    created_at      DATETIME(6)       NOT NULL,
    expires_at      DATETIME(6)       NOT NULL,
    decided_at      DATETIME(6),
    decided_by      SMALLINT UNSIGNED,
    comment         VARCHAR(2000)     NOT NULL DEFAULT '',

    CONSTRAINT uq_approvals_approval_id UNIQUE (approval_id),
    CONSTRAINT uq_approvals_exec UNIQUE (workflow_id, exec_id),
    CONSTRAINT fk_approval_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE approval_recipients (
    approval_id  VARCHAR(36)                NOT NULL,
    position     SMALLINT UNSIGNED          NOT NULL,
    channel      ENUM('email', 'whatsapp')  NOT NULL,
    address      VARCHAR(320)               NOT NULL,
    name         VARCHAR(200)               NOT NULL DEFAULT '',
    token_hash   CHAR(64),
    notified_at  DATETIME(6),
    error        VARCHAR(500)               NOT NULL DEFAULT '',

    PRIMARY KEY (approval_id, position),
    CONSTRAINT uq_approval_recipient_token UNIQUE (token_hash),
    CONSTRAINT fk_approval_recipient FOREIGN KEY (approval_id)
        REFERENCES approvals (approval_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

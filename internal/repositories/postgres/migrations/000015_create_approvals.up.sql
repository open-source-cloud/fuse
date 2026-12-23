-- ADR-0046: human approvals. A workflow node asks one or more people and waits for the first
-- answer. Only the SHA-256 hash of each person's link token is stored.

CREATE TYPE approval_status AS ENUM ('pending', 'approved', 'rejected', 'expired');
CREATE TYPE approval_channel AS ENUM ('email', 'whatsapp');

CREATE TABLE approvals (
    id              BIGSERIAL        PRIMARY KEY,
    approval_id     VARCHAR(36)      NOT NULL UNIQUE,
    workflow_id     VARCHAR(36)      NOT NULL,
    exec_id         VARCHAR(64)      NOT NULL,
    title           VARCHAR(200)     NOT NULL,
    message         TEXT             NOT NULL,
    language        VARCHAR(8)       NOT NULL,
    fail_on_reject  BOOLEAN          NOT NULL,
    status          approval_status  NOT NULL DEFAULT 'pending',
    created_at      TIMESTAMPTZ      NOT NULL,
    expires_at      TIMESTAMPTZ      NOT NULL,
    decided_at      TIMESTAMPTZ,
    decided_by      SMALLINT,
    comment         VARCHAR(2000)    NOT NULL DEFAULT '',

    CONSTRAINT uq_approvals_exec UNIQUE (workflow_id, exec_id),
    CONSTRAINT fk_approval_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id)
);

CREATE TABLE approval_recipients (
    approval_id  VARCHAR(36)       NOT NULL
        REFERENCES approvals (approval_id) ON DELETE CASCADE,
    position     SMALLINT          NOT NULL,
    channel      approval_channel  NOT NULL,
    address      VARCHAR(320)      NOT NULL,
    name         VARCHAR(200)      NOT NULL DEFAULT '',
    token_hash   CHAR(64)          UNIQUE,
    notified_at  TIMESTAMPTZ,
    error        VARCHAR(500)      NOT NULL DEFAULT '',

    PRIMARY KEY (approval_id, position)
);

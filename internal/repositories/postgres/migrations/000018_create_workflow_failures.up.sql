-- ADR-0057: notices about failed workflows. A workflow has at most one failure here, which is what
-- keeps a second attempt or another replica from sending the same notice again.

CREATE TYPE failure_notice_status AS ENUM ('pending', 'sent', 'failed');
CREATE TYPE failure_notice_channel AS ENUM ('email', 'telegram', 'whatsapp', 'webhook');

CREATE TABLE workflow_failures (
    workflow_id  VARCHAR(36)   PRIMARY KEY
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    node_id      VARCHAR(255)  NOT NULL DEFAULT '',
    error        TEXT          NOT NULL,
    failed_at    TIMESTAMPTZ   NOT NULL
);

CREATE TABLE failure_notices (
    workflow_id      VARCHAR(36)             NOT NULL
        REFERENCES workflow_failures (workflow_id) ON DELETE CASCADE,
    position         SMALLINT                NOT NULL,
    channel          failure_notice_channel  NOT NULL,
    status           failure_notice_status   NOT NULL DEFAULT 'pending',
    attempts         SMALLINT                NOT NULL DEFAULT 0,
    next_attempt_at  TIMESTAMPTZ             NOT NULL,
    sent_at          TIMESTAMPTZ,
    error            VARCHAR(500)            NOT NULL DEFAULT '',

    PRIMARY KEY (workflow_id, position)
);

CREATE INDEX idx_failure_notices_pending ON failure_notices (next_attempt_at) WHERE status = 'pending';

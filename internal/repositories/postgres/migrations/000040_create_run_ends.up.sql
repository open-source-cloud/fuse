-- ADR-0099: notices about runs that ended. A run has one row in run_ends for each time it ended, by
-- the place of the end in its journal, so a crash or another replica does not add a second one. Only
-- runs that somebody has to be told about are here.

CREATE TYPE run_end_state AS ENUM ('finished', 'error', 'cancelled');
CREATE TYPE run_end_notice_source AS ENUM ('workflow', 'engine');
CREATE TYPE run_end_notice_status AS ENUM ('pending', 'sent', 'failed');

CREATE TABLE run_ends (
    workflow_id  VARCHAR(36)    NOT NULL
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    sequence     BIGINT         NOT NULL,
    state        run_end_state  NOT NULL,
    node_id      VARCHAR(255)   NOT NULL DEFAULT '',
    error        TEXT           NOT NULL,
    ended_at     TIMESTAMPTZ    NOT NULL,

    PRIMARY KEY (workflow_id, sequence)
);

CREATE TABLE run_end_notices (
    workflow_id      VARCHAR(36)            NOT NULL,
    sequence         BIGINT                 NOT NULL,
    source           run_end_notice_source  NOT NULL,
    position         SMALLINT               NOT NULL,
    status           run_end_notice_status  NOT NULL DEFAULT 'pending',
    attempts         SMALLINT               NOT NULL DEFAULT 0,
    next_attempt_at  TIMESTAMPTZ            NOT NULL,
    sent_at          TIMESTAMPTZ,
    error            VARCHAR(500)           NOT NULL DEFAULT '',

    PRIMARY KEY (workflow_id, sequence, source, position),
    FOREIGN KEY (workflow_id, sequence)
        REFERENCES run_ends (workflow_id, sequence) ON DELETE CASCADE
);

CREATE INDEX idx_run_end_notices_pending ON run_end_notices (next_attempt_at) WHERE status = 'pending';

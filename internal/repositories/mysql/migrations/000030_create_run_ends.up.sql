-- ADR-0099: notices about runs that ended. A run has one row in run_ends for each time it ended, by
-- the place of the end in its journal, so a crash or another replica does not add a second one. Only
-- runs that somebody has to be told about are here. Mirrors PostgreSQL migration 000040.

CREATE TABLE run_ends (
    workflow_id  VARCHAR(36)                             NOT NULL,
    sequence     BIGINT UNSIGNED                         NOT NULL,
    state        ENUM('finished', 'error', 'cancelled')  NOT NULL,
    node_id      VARCHAR(255)                            NOT NULL DEFAULT '',
    error        TEXT                                    NOT NULL,
    ended_at     DATETIME(6)                             NOT NULL,

    PRIMARY KEY (workflow_id, sequence),
    CONSTRAINT fk_run_end FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE run_end_notices (
    workflow_id      VARCHAR(36)                        NOT NULL,
    sequence         BIGINT UNSIGNED                    NOT NULL,
    source           ENUM('workflow', 'engine')         NOT NULL,
    position         SMALLINT UNSIGNED                  NOT NULL,
    status           ENUM('pending', 'sent', 'failed')  NOT NULL DEFAULT 'pending',
    attempts         SMALLINT UNSIGNED                  NOT NULL DEFAULT 0,
    next_attempt_at  DATETIME(6)                        NOT NULL,
    sent_at          DATETIME(6),
    error            VARCHAR(500)                       NOT NULL DEFAULT '',

    PRIMARY KEY (workflow_id, sequence, source, position),
    INDEX idx_run_end_notices_pending (status, next_attempt_at),
    CONSTRAINT fk_run_end_notice FOREIGN KEY (workflow_id, sequence)
        REFERENCES run_ends (workflow_id, sequence) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

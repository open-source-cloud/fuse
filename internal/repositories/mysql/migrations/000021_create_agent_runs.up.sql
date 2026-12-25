-- ADR-0070: agent runs that survive a restart. A session holds the turns of a conversation, a run
-- what one node execution used, and a tool call is stored before the tool starts, so an action is
-- never repeated without knowing it. Payloads are opaque bytes in the agent library's own
-- encoding; what Fuse reads has a column. Mirrors PostgreSQL migration 000031.

CREATE TABLE agent_sessions (
    id             BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    app_name       VARCHAR(100)     NOT NULL,
    user_id        VARCHAR(260)     NOT NULL,
    session_id     VARCHAR(200)     NOT NULL,
    workflow_id    VARCHAR(36),
    last_sequence  BIGINT UNSIGNED  NOT NULL DEFAULT 0,
    updated_at     DATETIME(6)      NOT NULL,

    CONSTRAINT uq_agent_session UNIQUE (app_name, user_id, session_id),
    CONSTRAINT fk_agent_session_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE agent_session_events (
    id                BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    agent_session_id  BIGINT UNSIGNED  NOT NULL,
    sequence          BIGINT UNSIGNED  NOT NULL,
    event_id          VARCHAR(100)     NOT NULL,
    invocation_id     VARCHAR(100)     NOT NULL,
    author            VARCHAR(200)     NOT NULL,
    occurred_at       DATETIME(6)      NOT NULL,
    payload           LONGBLOB         NOT NULL,

    CONSTRAINT uq_agent_session_event UNIQUE (agent_session_id, sequence),
    CONSTRAINT fk_agent_session_event FOREIGN KEY (agent_session_id)
        REFERENCES agent_sessions (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE agent_session_state (
    id                BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    agent_session_id  BIGINT UNSIGNED  NOT NULL,
    name              VARCHAR(200)     NOT NULL,
    value             LONGBLOB         NOT NULL,

    CONSTRAINT uq_agent_session_state UNIQUE (agent_session_id, name),
    CONSTRAINT fk_agent_session_state FOREIGN KEY (agent_session_id)
        REFERENCES agent_sessions (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- State shared by the sessions of one user, or of the whole app when user_id is empty.
CREATE TABLE agent_shared_state (
    id        BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    app_name  VARCHAR(100)     NOT NULL,
    user_id   VARCHAR(260)     NOT NULL DEFAULT '',
    name      VARCHAR(200)     NOT NULL,
    value     LONGBLOB         NOT NULL,

    CONSTRAINT uq_agent_shared_state UNIQUE (app_name, user_id, name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE agent_runs (
    id                 BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id        VARCHAR(36)      NOT NULL,
    exec_id            VARCHAR(64)      NOT NULL,
    started_at         DATETIME(6)      NOT NULL,
    prompt_tokens      BIGINT UNSIGNED  NOT NULL DEFAULT 0,
    completion_tokens  BIGINT UNSIGNED  NOT NULL DEFAULT 0,
    total_tokens       BIGINT UNSIGNED  NOT NULL DEFAULT 0,
    worked_ms          BIGINT UNSIGNED  NOT NULL DEFAULT 0,

    CONSTRAINT uq_agent_run_exec UNIQUE (workflow_id, exec_id),
    CONSTRAINT fk_agent_run_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE agent_tool_calls (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    agent_run_id  BIGINT UNSIGNED  NOT NULL,
    turn          INT UNSIGNED     NOT NULL,
    call_id       VARCHAR(255)     NOT NULL,
    tool          VARCHAR(255)     NOT NULL,
    fingerprint   VARCHAR(64)      NOT NULL,
    status        ENUM('running', 'succeeded', 'failed', 'unknown') NOT NULL DEFAULT 'running',
    started_at    DATETIME(6)      NOT NULL,
    finished_at   DATETIME(6),
    result        LONGBLOB,
    error         MEDIUMTEXT       NOT NULL,

    CONSTRAINT uq_agent_tool_call UNIQUE (agent_run_id, turn, call_id),
    CONSTRAINT fk_agent_tool_call_run FOREIGN KEY (agent_run_id)
        REFERENCES agent_runs (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

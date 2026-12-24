-- ADR-0070: agent runs that survive a restart. A session holds the turns of a conversation, a run
-- what one node execution used, and a tool call is stored before the tool starts, so an action is
-- never repeated without knowing it. Payloads are opaque bytes in the agent library's own
-- encoding; what Fuse reads has a column.

CREATE TYPE agent_tool_call_status AS ENUM ('running', 'succeeded', 'failed', 'unknown');

CREATE TABLE agent_sessions (
    id             BIGSERIAL     PRIMARY KEY,
    app_name       VARCHAR(100)  NOT NULL,
    user_id        VARCHAR(200)  NOT NULL,
    session_id     VARCHAR(200)  NOT NULL,
    workflow_id    VARCHAR(36)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    last_sequence  BIGINT        NOT NULL DEFAULT 0,
    updated_at     TIMESTAMPTZ   NOT NULL,

    CONSTRAINT uq_agent_session UNIQUE (app_name, user_id, session_id)
);
CREATE INDEX idx_agent_sessions_workflow ON agent_sessions (workflow_id);

CREATE TABLE agent_session_events (
    id                BIGSERIAL     PRIMARY KEY,
    agent_session_id  BIGINT        NOT NULL
        REFERENCES agent_sessions (id) ON DELETE CASCADE,
    sequence          BIGINT        NOT NULL,
    event_id          VARCHAR(100)  NOT NULL,
    invocation_id     VARCHAR(100)  NOT NULL,
    author            VARCHAR(200)  NOT NULL,
    occurred_at       TIMESTAMPTZ   NOT NULL,
    payload           BYTEA         NOT NULL,

    CONSTRAINT uq_agent_session_event UNIQUE (agent_session_id, sequence)
);

CREATE TABLE agent_session_state (
    id                BIGSERIAL     PRIMARY KEY,
    agent_session_id  BIGINT        NOT NULL
        REFERENCES agent_sessions (id) ON DELETE CASCADE,
    name              VARCHAR(200)  NOT NULL,
    value             BYTEA         NOT NULL,

    CONSTRAINT uq_agent_session_state UNIQUE (agent_session_id, name)
);

-- State shared by the sessions of one user, or of the whole app when user_id is empty.
CREATE TABLE agent_shared_state (
    id        BIGSERIAL     PRIMARY KEY,
    app_name  VARCHAR(100)  NOT NULL,
    user_id   VARCHAR(200)  NOT NULL DEFAULT '',
    name      VARCHAR(200)  NOT NULL,
    value     BYTEA         NOT NULL,

    CONSTRAINT uq_agent_shared_state UNIQUE (app_name, user_id, name)
);

CREATE TABLE agent_runs (
    id                 BIGSERIAL    PRIMARY KEY,
    workflow_id        VARCHAR(36)  NOT NULL
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    exec_id            VARCHAR(64)  NOT NULL,
    started_at         TIMESTAMPTZ  NOT NULL,
    prompt_tokens      BIGINT       NOT NULL DEFAULT 0,
    completion_tokens  BIGINT       NOT NULL DEFAULT 0,
    total_tokens       BIGINT       NOT NULL DEFAULT 0,
    worked_ms          BIGINT       NOT NULL DEFAULT 0,

    CONSTRAINT uq_agent_run_exec UNIQUE (workflow_id, exec_id)
);

CREATE TABLE agent_tool_calls (
    id            BIGSERIAL               PRIMARY KEY,
    agent_run_id  BIGINT                  NOT NULL
        REFERENCES agent_runs (id) ON DELETE CASCADE,
    turn          INTEGER                 NOT NULL,
    call_id       VARCHAR(255)            NOT NULL,
    tool          VARCHAR(255)            NOT NULL,
    fingerprint   VARCHAR(64)             NOT NULL,
    status        agent_tool_call_status  NOT NULL DEFAULT 'running',
    started_at    TIMESTAMPTZ             NOT NULL,
    finished_at   TIMESTAMPTZ,
    result        BYTEA,
    error         TEXT                    NOT NULL DEFAULT '',

    CONSTRAINT uq_agent_tool_call UNIQUE (agent_run_id, turn, call_id)
);

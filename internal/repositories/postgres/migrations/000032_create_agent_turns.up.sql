-- ADR-0072: conversations with an agent. A conversation is a session that no workflow owns, and a
-- turn is one message being answered by one agent run. The events of a turn join the conversation
-- when it ends, so messages answered at the same time do not mix. Mirrors MySQL migration 000022.

CREATE TABLE agent_turns (
    id                BIGSERIAL    PRIMARY KEY,
    agent_session_id  BIGINT       NOT NULL
        REFERENCES agent_sessions (id) ON DELETE CASCADE,
    workflow_id       VARCHAR(36)  NOT NULL
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    exec_id           VARCHAR(64)  NOT NULL,
    message           TEXT         NOT NULL,
    started_at        TIMESTAMPTZ  NOT NULL,
    ended_at          TIMESTAMPTZ,

    CONSTRAINT uq_agent_turn_run UNIQUE (workflow_id, exec_id)
);

CREATE INDEX idx_agent_turns_session ON agent_turns (agent_session_id);
CREATE INDEX idx_agent_sessions_updated ON agent_sessions (updated_at);

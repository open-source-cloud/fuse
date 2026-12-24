-- ADR-0072: conversations with an agent. A conversation is a session that no workflow owns, and a
-- turn is one message being answered by one agent run. The events of a turn join the conversation
-- when it ends, so messages answered at the same time do not mix. Mirrors PostgreSQL migration 000032.

CREATE TABLE agent_turns (
    id                BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    agent_session_id  BIGINT UNSIGNED  NOT NULL,
    workflow_id       VARCHAR(36)      NOT NULL,
    exec_id           VARCHAR(64)      NOT NULL,
    message           MEDIUMTEXT       NOT NULL,
    started_at        DATETIME(6)      NOT NULL,
    ended_at          DATETIME(6),

    CONSTRAINT uq_agent_turn_run UNIQUE (workflow_id, exec_id),
    CONSTRAINT fk_agent_turn_session FOREIGN KEY (agent_session_id)
        REFERENCES agent_sessions (id) ON DELETE CASCADE,
    CONSTRAINT fk_agent_turn_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE INDEX idx_agent_sessions_updated ON agent_sessions (updated_at);

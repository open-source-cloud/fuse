-- ADR-0071: slow tools of an agent. The agent stops while the engine runs them. A wait belongs to one
-- tool call and is open while that call is running. The arguments are the model's own bytes, and
-- credentials in the bound inputs are stored as references. Mirrors PostgreSQL migration 000031.

CREATE TABLE agent_tool_waits (
    id                  BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    agent_tool_call_id  BIGINT UNSIGNED  NOT NULL,
    exec_id             VARCHAR(64)      NOT NULL,
    function_id         VARCHAR(255)     NOT NULL,
    state               ENUM('requested', 'started', 'accepted') NOT NULL DEFAULT 'requested',
    restartable         BOOLEAN          NOT NULL DEFAULT FALSE,
    reference           VARCHAR(64)      NOT NULL DEFAULT '',
    wake_at             DATETIME(6),
    input               LONGBLOB         NOT NULL,
    bound_input         BLOB             NOT NULL,

    CONSTRAINT uq_agent_tool_wait_call UNIQUE (agent_tool_call_id),
    CONSTRAINT uq_agent_tool_wait_exec UNIQUE (exec_id),
    CONSTRAINT fk_agent_tool_wait_call FOREIGN KEY (agent_tool_call_id)
        REFERENCES agent_tool_calls (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

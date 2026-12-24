-- ADR-0071: slow tools of an agent. The agent stops while the engine runs them. A wait belongs to one
-- tool call and is open while that call is running. The arguments are the model's own bytes, and
-- credentials in the bound inputs are stored as references. Mirrors MySQL migration 000022.

CREATE TYPE agent_tool_wait_state AS ENUM ('requested', 'started', 'accepted');

CREATE TABLE agent_tool_waits (
    id                  BIGSERIAL              PRIMARY KEY,
    agent_tool_call_id  BIGINT                 NOT NULL
        REFERENCES agent_tool_calls (id) ON DELETE CASCADE,
    exec_id             VARCHAR(64)            NOT NULL,
    function_id         VARCHAR(255)           NOT NULL,
    state               agent_tool_wait_state  NOT NULL DEFAULT 'requested',
    restartable         BOOLEAN                NOT NULL DEFAULT FALSE,
    reference           VARCHAR(64)            NOT NULL DEFAULT '',
    wake_at             TIMESTAMPTZ,
    input               BYTEA                  NOT NULL,
    bound_input         BYTEA                  NOT NULL,

    CONSTRAINT uq_agent_tool_wait_call UNIQUE (agent_tool_call_id),
    CONSTRAINT uq_agent_tool_wait_exec UNIQUE (exec_id)
);

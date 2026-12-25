-- ADR-0074: what agents remember about a person or thing across conversations. One row per message,
-- text only. The memory belongs to no workflow or conversation, so it stays when those are deleted.
-- Mirrors MySQL migration 000024.

CREATE TABLE agent_memories (
    id           BIGSERIAL     PRIMARY KEY,
    environment  VARCHAR(128)  NOT NULL,
    schema_id    VARCHAR(128)  NOT NULL,
    memory_id    VARCHAR(128)  NOT NULL,
    event_id     VARCHAR(100)  NOT NULL,
    author       VARCHAR(200)  NOT NULL,
    occurred_at  TIMESTAMPTZ   NOT NULL,
    content      TEXT          NOT NULL,

    CONSTRAINT uq_agent_memory_event UNIQUE (event_id)
);

CREATE INDEX idx_agent_memories_key ON agent_memories (environment, schema_id, memory_id, occurred_at);
CREATE INDEX idx_agent_memories_occurred ON agent_memories (occurred_at);

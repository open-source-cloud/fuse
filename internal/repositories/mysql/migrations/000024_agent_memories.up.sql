-- ADR-0074: what agents remember about a person or thing across conversations. One row per message,
-- text only. The memory belongs to no workflow or conversation, so it stays when those are deleted.
-- Mirrors PostgreSQL migration 000034.

CREATE TABLE agent_memories (
    id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    environment  VARCHAR(128)     NOT NULL,
    schema_id    VARCHAR(128)     NOT NULL,
    memory_id    VARCHAR(128)     NOT NULL,
    event_id     VARCHAR(100)     NOT NULL,
    author       VARCHAR(200)     NOT NULL,
    occurred_at  DATETIME(6)      NOT NULL,
    content      TEXT             NOT NULL,

    CONSTRAINT uq_agent_memory_event UNIQUE (event_id),
    INDEX idx_agent_memories_key (environment, schema_id, memory_id, occurred_at),
    INDEX idx_agent_memories_occurred (occurred_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- MySQL schema for durable persistence. This first migration covers PostgreSQL migrations
-- 000001 to 000011 in one step; each later MySQL migration mirrors one later PostgreSQL
-- migration and names it in its header. Types are translated to MySQL 8:
--   BIGSERIAL       -> BIGINT UNSIGNED AUTO_INCREMENT
--   TIMESTAMPTZ     -> DATETIME(6), always written in UTC (the connection sets time_zone to +00:00)
--   ENUM types      -> inline ENUM columns
--   SMALLINT thread -> SMALLINT UNSIGNED (FUSE thread IDs are uint16)
--   arrays          -> child tables (no JSON columns)
--   BYTEA           -> BLOB
-- Tables use utf8mb4_bin so identifier lookups are case-sensitive, as they are in PostgreSQL.
-- There is no LISTEN/NOTIFY trigger: HA nodes rely on the periodic claim sweep instead.

CREATE TABLE workflows (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id     VARCHAR(36)     NOT NULL,
    schema_id       VARCHAR(128)    NOT NULL,
    state           ENUM('untriggered', 'running', 'sleeping', 'finished', 'error', 'cancelled')
                                    NOT NULL DEFAULT 'untriggered',
    output_ref      VARCHAR(512),
    snapshot_ref    VARCHAR(512),
    environment     VARCHAR(128)    NOT NULL DEFAULT 'default',
    claimed_by      VARCHAR(128),
    claimed_at      DATETIME(6),
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_workflows_workflow_id UNIQUE (workflow_id),
    INDEX idx_workflows_state (state),
    INDEX idx_workflows_claimed (claimed_by, state),
    INDEX idx_workflows_schema (schema_id),
    INDEX idx_workflows_created (created_at),
    INDEX idx_workflows_environment (environment)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE sub_workflow_refs (
    id                  BIGINT UNSIGNED     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    child_workflow_id   VARCHAR(36)         NOT NULL,
    parent_workflow_id  VARCHAR(36)         NOT NULL,
    parent_thread_id    SMALLINT UNSIGNED   NOT NULL,
    parent_exec_id      VARCHAR(64)         NOT NULL,
    child_schema_id     VARCHAR(128)        NOT NULL,
    async               BOOLEAN             NOT NULL DEFAULT FALSE,
    created_at          DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_subwf_child UNIQUE (child_workflow_id),
    INDEX idx_subwf_parent (parent_workflow_id),
    CONSTRAINT fk_subwf_parent FOREIGN KEY (parent_workflow_id)
        REFERENCES workflows (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE journal_entries (
    id                  BIGINT UNSIGNED     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id         VARCHAR(36)         NOT NULL,
    sequence            BIGINT UNSIGNED     NOT NULL,
    entry_type          ENUM(
                            'step:started', 'step:completed', 'step:failed', 'step:retrying',
                            'step:manual-retry',
                            'thread:created', 'thread:finished',
                            'state:changed',
                            'sleep:started', 'sleep:completed',
                            'awakeable:created', 'awakeable:resolved',
                            'subworkflow:started', 'subworkflow:completed'
                        )                   NOT NULL,
    thread_id           SMALLINT UNSIGNED   NOT NULL DEFAULT 0,
    function_node_id    VARCHAR(128),
    exec_id             VARCHAR(64),
    state               ENUM('untriggered', 'running', 'sleeping', 'finished', 'error', 'cancelled'),
    input_ref           VARCHAR(512),
    result_ref          VARCHAR(512),
    data_ref            VARCHAR(512),
    created_at          DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_journal_wf_seq UNIQUE (workflow_id, sequence),
    INDEX idx_journal_wf_type (workflow_id, entry_type),
    INDEX idx_journal_created (created_at),
    CONSTRAINT fk_journal_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- Parent threads of a journal entry (PostgreSQL stores them as SMALLINT[]).
CREATE TABLE journal_entry_parent_threads (
    workflow_id         VARCHAR(36)         NOT NULL,
    sequence            BIGINT UNSIGNED     NOT NULL,
    position            SMALLINT UNSIGNED   NOT NULL,
    parent_thread_id    SMALLINT UNSIGNED   NOT NULL,

    PRIMARY KEY (workflow_id, sequence, position),
    CONSTRAINT fk_journal_parent_entry FOREIGN KEY (workflow_id, sequence)
        REFERENCES journal_entries (workflow_id, sequence) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE graph_schemas (
    id                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id           VARCHAR(128)    NOT NULL,
    name                VARCHAR(100)    NOT NULL,
    timeout_total_ns    BIGINT,
    definition_ref      VARCHAR(512)    NOT NULL,
    active_version      INT             NOT NULL DEFAULT 1,
    created_at          DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at          DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_graph_schemas_schema_id UNIQUE (schema_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE graph_schema_tags (
    id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id   VARCHAR(128)    NOT NULL,
    `key`       VARCHAR(64)     NOT NULL,
    `value`     VARCHAR(256)    NOT NULL,

    CONSTRAINT uq_schema_tag UNIQUE (schema_id, `key`),
    CONSTRAINT fk_schema_tag FOREIGN KEY (schema_id)
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE graph_schema_metadata (
    id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id   VARCHAR(128)    NOT NULL,
    `key`       VARCHAR(64)     NOT NULL,
    `value`     VARCHAR(1024)   NOT NULL,

    CONSTRAINT uq_schema_meta UNIQUE (schema_id, `key`),
    CONSTRAINT fk_schema_meta FOREIGN KEY (schema_id)
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE graph_schema_nodes (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id       VARCHAR(128)    NOT NULL,
    node_id         VARCHAR(128)    NOT NULL,
    function_ref    VARCHAR(256)    NOT NULL,

    CONSTRAINT uq_schema_node UNIQUE (schema_id, node_id),
    INDEX idx_schema_nodes_func (function_ref),
    CONSTRAINT fk_schema_node FOREIGN KEY (schema_id)
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE graph_schema_versions (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    schema_id       VARCHAR(128)    NOT NULL,
    version         INT             NOT NULL,
    definition_ref  VARCHAR(512)    NOT NULL,
    created_by      VARCHAR(256),
    comment         VARCHAR(1024),
    is_active       BOOLEAN         NOT NULL DEFAULT FALSE,
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_schema_version UNIQUE (schema_id, version),
    INDEX idx_schema_versions_active (schema_id, is_active),
    CONSTRAINT fk_schema_version FOREIGN KEY (schema_id)
        REFERENCES graph_schemas (schema_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE awakeables (
    id              BIGINT UNSIGNED     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    awakeable_id    VARCHAR(36)         NOT NULL,
    workflow_id     VARCHAR(36)         NOT NULL,
    exec_id         VARCHAR(64)         NOT NULL,
    thread_id       SMALLINT UNSIGNED   NOT NULL,
    status          ENUM('pending', 'resolved', 'timed_out', 'cancelled') NOT NULL DEFAULT 'pending',
    timeout_ns      BIGINT,
    deadline_at     DATETIME(6),
    result_ref      VARCHAR(512),
    created_at      DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at      DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_awakeables_awakeable_id UNIQUE (awakeable_id),
    INDEX idx_awakeables_wf_status (workflow_id, status),
    CONSTRAINT fk_awakeable_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE packages (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    package_id      VARCHAR(128)    NOT NULL,
    definition_ref  VARCHAR(512)    NOT NULL,
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_packages_package_id UNIQUE (package_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE package_tags (
    id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    package_id  VARCHAR(128)    NOT NULL,
    `key`       VARCHAR(64)     NOT NULL,
    `value`     VARCHAR(256)    NOT NULL,

    CONSTRAINT uq_pkg_tag UNIQUE (package_id, `key`),
    CONSTRAINT fk_pkg_tag FOREIGN KEY (package_id)
        REFERENCES packages (package_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE package_functions (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    package_id      VARCHAR(128)    NOT NULL,
    function_id     VARCHAR(128)    NOT NULL,
    transport       ENUM('internal', 'http', 'grpc') NOT NULL,

    CONSTRAINT uq_pkg_func UNIQUE (package_id, function_id),
    CONSTRAINT fk_pkg_func FOREIGN KEY (package_id)
        REFERENCES packages (package_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE node_heartbeats (
    id          BIGINT UNSIGNED     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    node_id     VARCHAR(128)        NOT NULL,
    host        VARCHAR(256),
    port        SMALLINT UNSIGNED,
    started_at  DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    last_seen   DATETIME(6)         NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_node_heartbeats_node_id UNIQUE (node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE idempotency_keys (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    idempotency_key VARCHAR(512)    NOT NULL,
    workflow_id     VARCHAR(36)     NOT NULL,
    expires_at      DATETIME(6)     NOT NULL,
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_idempotency_key UNIQUE (idempotency_key),
    INDEX idx_idempotency_keys_expires_at (expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE execution_traces (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id     VARCHAR(36)     NOT NULL,
    schema_id       VARCHAR(128)    NOT NULL,
    status          ENUM('untriggered', 'running', 'sleeping', 'finished', 'error', 'cancelled') NOT NULL,
    triggered_at    DATETIME(6)     NOT NULL,
    completed_at    DATETIME(6),
    duration        VARCHAR(32),
    error           VARCHAR(2048),
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_execution_traces_workflow_id UNIQUE (workflow_id),
    INDEX idx_traces_schema (schema_id, triggered_at DESC),
    INDEX idx_traces_status (status),
    CONSTRAINT fk_trace_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE execution_trace_steps (
    id                  BIGINT UNSIGNED     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id         VARCHAR(36)         NOT NULL,
    exec_id             VARCHAR(64)         NOT NULL,
    thread_id           SMALLINT UNSIGNED   NOT NULL DEFAULT 0,
    function_node_id    VARCHAR(128)        NOT NULL,
    started_at          DATETIME(6)         NOT NULL,
    completed_at        DATETIME(6),
    duration            VARCHAR(32),
    input_ref           VARCHAR(512),
    output_ref          VARCHAR(512),
    status              VARCHAR(32)         NOT NULL,
    attempt             INT                 NOT NULL DEFAULT 1,
    error               VARCHAR(2048),

    INDEX idx_trace_steps_workflow (workflow_id),
    CONSTRAINT fk_trace_step_workflow FOREIGN KEY (workflow_id)
        REFERENCES execution_traces (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE secrets (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    environment     VARCHAR(128)    NOT NULL,
    name            VARCHAR(255)    NOT NULL,
    encrypted_value BLOB            NOT NULL,
    source          VARCHAR(50)     NOT NULL DEFAULT 'manual',
    created_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at      DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_secrets_env_name UNIQUE (environment, name),
    INDEX idx_secrets_environment (environment)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE environments (
    id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    name        VARCHAR(128)    NOT NULL,
    description VARCHAR(512)    NOT NULL DEFAULT '',
    created_at  DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at  DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_environments_name UNIQUE (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

INSERT INTO environments (name, description) VALUES ('default', 'Default environment');

CREATE TABLE credentials (
    id          VARCHAR(128)    NOT NULL PRIMARY KEY,
    type        VARCHAR(128)    NOT NULL,
    description VARCHAR(512)    NOT NULL DEFAULT '',
    created_at  DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at  DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- Field names of a credential (PostgreSQL stores them as TEXT[]). The service keeps them as a
-- sorted set, so the table is a plain set and reads order by field_name.
CREATE TABLE credential_fields (
    credential_id   VARCHAR(128)    NOT NULL,
    field_name      VARCHAR(128)    NOT NULL,

    PRIMARY KEY (credential_id, field_name),
    CONSTRAINT fk_credential_field FOREIGN KEY (credential_id)
        REFERENCES credentials (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

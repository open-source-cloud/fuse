-- ADR-0097: steps that a worker takes from the engine. A row is one try of a step. It is free when
-- free_at has passed: at once when it is new, after the lease when a worker has it. The input is in
-- the object store. Mirrors PostgreSQL migration 000038.

ALTER TABLE package_functions
    MODIFY transport ENUM('internal', 'http', 'grpc', 'rest', 'pull') NOT NULL;

CREATE TABLE worker_tasks (
    id             BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    workflow_id    VARCHAR(36)      NOT NULL,
    exec_id        VARCHAR(64)      NOT NULL,
    package_id     VARCHAR(128)     NOT NULL,
    function_id    VARCHAR(256)     NOT NULL,
    environment    VARCHAR(128)     NOT NULL,
    retry          INT UNSIGNED     NOT NULL,
    accepts_files  BOOLEAN          NOT NULL,
    input_ref      VARCHAR(512)     NOT NULL,
    deliveries     INT UNSIGNED     NOT NULL DEFAULT 0,
    lease          VARCHAR(64)      NOT NULL DEFAULT '',
    worker         VARCHAR(128)     NOT NULL DEFAULT '',
    free_at        DATETIME(6)      NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    created_at     DATETIME(6)      NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    finished_at    DATETIME(6),

    CONSTRAINT uq_worker_tasks_exec UNIQUE (workflow_id, exec_id),
    INDEX idx_worker_tasks_package (package_id, finished_at, id),
    INDEX idx_worker_tasks_free (finished_at, free_at),
    CONSTRAINT fk_worker_task_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- A key with the worker scope takes steps of these packages only.
ALTER TABLE api_key_scopes
    MODIFY scope ENUM('read', 'write', 'admin', 'worker') NOT NULL;

CREATE TABLE api_key_packages (
    api_key_id  VARCHAR(32)   NOT NULL,
    package_id  VARCHAR(128)  NOT NULL,

    PRIMARY KEY (api_key_id, package_id),
    CONSTRAINT fk_api_key_package FOREIGN KEY (api_key_id)
        REFERENCES api_keys (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

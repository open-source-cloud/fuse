-- ADR-0097: steps that a worker takes from the engine. A row is one try of a step. It is free when
-- free_at has passed: at once when it is new, after the lease when a worker has it. The input is in
-- the object store.

ALTER TYPE transport_type ADD VALUE IF NOT EXISTS 'pull';

CREATE TABLE worker_tasks (
    id             BIGSERIAL     PRIMARY KEY,
    workflow_id    VARCHAR(36)   NOT NULL REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    exec_id        VARCHAR(64)   NOT NULL,
    package_id     VARCHAR(128)  NOT NULL,
    function_id    VARCHAR(256)  NOT NULL,
    environment    VARCHAR(128)  NOT NULL,
    retry          INT           NOT NULL,
    accepts_files  BOOLEAN       NOT NULL,
    input_ref      VARCHAR(512)  NOT NULL,
    deliveries     INT           NOT NULL DEFAULT 0,
    lease          VARCHAR(64)   NOT NULL DEFAULT '',
    worker         VARCHAR(128)  NOT NULL DEFAULT '',
    free_at        TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    created_at     TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,

    CONSTRAINT uq_worker_tasks_exec UNIQUE (workflow_id, exec_id)
);

CREATE INDEX idx_worker_tasks_package ON worker_tasks (package_id, id) WHERE finished_at IS NULL;
CREATE INDEX idx_worker_tasks_free ON worker_tasks (free_at) WHERE finished_at IS NULL;

-- A key with the worker scope takes steps of these packages only.
CREATE TABLE api_key_packages (
    api_key_id  VARCHAR(32)   NOT NULL REFERENCES api_keys (id) ON DELETE CASCADE,
    package_id  VARCHAR(128)  NOT NULL,

    PRIMARY KEY (api_key_id, package_id)
);

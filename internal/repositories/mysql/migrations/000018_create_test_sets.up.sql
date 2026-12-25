-- ADR-0083: saved examples for the AI steps of a workflow, and the score of each run over them. The
-- content of examples, answers and plans is in the object store, under its SHA-256 hash. Mirrors
-- PostgreSQL migration 000028.

-- No foreign key to graph_schemas: a schema can go away without taking the examples with it.
CREATE TABLE test_sets (
    id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    test_set_id  VARCHAR(100)     NOT NULL,
    name         VARCHAR(200)     NOT NULL,
    schema_id    VARCHAR(128)     NOT NULL,
    step_id      VARCHAR(128)     NOT NULL DEFAULT '',
    mocks_hash   CHAR(64)         NOT NULL,
    created_at   DATETIME(6)      NOT NULL,
    updated_at   DATETIME(6)      NOT NULL,

    CONSTRAINT uq_test_sets_id UNIQUE (test_set_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE test_set_checks (
    test_set_id  VARCHAR(100)                                   NOT NULL,
    position     SMALLINT                                       NOT NULL,
    name         VARCHAR(100)                                   NOT NULL,
    field        VARCHAR(200)                                   NOT NULL,
    kind         ENUM('label', 'equals', 'number', 'contains')  NOT NULL,
    tolerance    DOUBLE                                         NOT NULL DEFAULT 0,

    PRIMARY KEY (test_set_id, position),
    CONSTRAINT uq_test_set_checks_name UNIQUE (test_set_id, name),
    CONSTRAINT fk_test_set_checks_set FOREIGN KEY (test_set_id)
        REFERENCES test_sets (test_set_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE test_set_examples (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT PRIMARY KEY,
    test_set_id   VARCHAR(100)     NOT NULL,
    example_id    VARCHAR(100)     NOT NULL,
    content_hash  CHAR(64)         NOT NULL,

    CONSTRAINT uq_test_set_examples_id UNIQUE (test_set_id, example_id),
    CONSTRAINT fk_test_set_examples_set FOREIGN KEY (test_set_id)
        REFERENCES test_sets (test_set_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- owner and heartbeat_at say which process is on the run, so another one can continue it.
CREATE TABLE test_runs (
    id              BIGINT UNSIGNED                                     NOT NULL AUTO_INCREMENT PRIMARY KEY,
    run_id          VARCHAR(36)                                         NOT NULL,
    test_set_id     VARCHAR(100)                                        NOT NULL,
    name            VARCHAR(200)                                        NOT NULL DEFAULT '',
    status          ENUM('running', 'finished', 'failed', 'cancelled')  NOT NULL,
    schema_version  INT                                                 NOT NULL,
    plan_hash       CHAR(64)                                            NOT NULL,
    error           TEXT                                                NOT NULL,
    created_at      DATETIME(6)                                         NOT NULL,
    finished_at     DATETIME(6),
    owner           VARCHAR(36),
    heartbeat_at    DATETIME(6),

    CONSTRAINT uq_test_runs_id UNIQUE (run_id),
    CONSTRAINT fk_test_runs_set FOREIGN KEY (test_set_id)
        REFERENCES test_sets (test_set_id) ON DELETE CASCADE,
    INDEX idx_test_runs_running (status, heartbeat_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- example_id has no foreign key: a run keeps its results when an example is deleted.
CREATE TABLE test_run_results (
    run_id             VARCHAR(36)                                   NOT NULL,
    position           INT                                           NOT NULL,
    example_id         VARCHAR(100)                                  NOT NULL,
    content_hash       CHAR(64)                                      NOT NULL,
    status             ENUM('pending', 'passed', 'failed', 'error')  NOT NULL DEFAULT 'pending',
    error              TEXT,
    prompt_tokens      INT                                           NOT NULL DEFAULT 0,
    completion_tokens  INT                                           NOT NULL DEFAULT 0,
    cost_nano_usd      BIGINT,
    duration_ms        BIGINT                                        NOT NULL DEFAULT 0,
    detail_hash        CHAR(64),

    PRIMARY KEY (run_id, position),
    CONSTRAINT fk_test_run_results_run FOREIGN KEY (run_id)
        REFERENCES test_runs (run_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE test_run_scores (
    run_id      VARCHAR(36)   NOT NULL,
    position    INT           NOT NULL,
    check_name  VARCHAR(100)  NOT NULL,
    passed      BOOLEAN       NOT NULL,

    PRIMARY KEY (run_id, position, check_name),
    CONSTRAINT fk_test_run_scores_result FOREIGN KEY (run_id, position)
        REFERENCES test_run_results (run_id, position) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE test_run_score_labels (
    run_id      VARCHAR(36)                 NOT NULL,
    position    INT                         NOT NULL,
    check_name  VARCHAR(100)                NOT NULL,
    side        ENUM('expected', 'actual')  NOT NULL,
    label       VARCHAR(200)                NOT NULL,

    PRIMARY KEY (run_id, position, check_name, side, label),
    CONSTRAINT fk_test_run_score_labels_score FOREIGN KEY (run_id, position, check_name)
        REFERENCES test_run_scores (run_id, position, check_name) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

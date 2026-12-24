-- ADR-0080: run a past execution again.

ALTER TABLE journal_entries
    MODIFY entry_type ENUM(
        'step:started', 'step:completed',
        'step:failed', 'step:retrying',
        'step:manual-retry', 'thread:created',
        'thread:finished', 'state:changed',
        'sleep:started', 'sleep:completed',
        'awakeable:created', 'awakeable:resolved',
        'subworkflow:started', 'subworkflow:completed',
        'foreach:started', 'foreach:iteration:started',
        'foreach:iteration:completed', 'foreach:completed',
        'replay:input', 'replay:start', 'replay:result'
    ) NOT NULL;

-- The version of the schema an execution started with. NULL on executions from before this column.
ALTER TABLE workflows ADD COLUMN schema_version INT NULL;

-- The source has no foreign key, because it can be deleted before its replay.
CREATE TABLE execution_replays (
    workflow_id         VARCHAR(36)     NOT NULL PRIMARY KEY,
    source_workflow_id  VARCHAR(36)     NOT NULL,

    INDEX idx_replays_source (source_workflow_id),
    CONSTRAINT fk_replay_workflow FOREIGN KEY (workflow_id)
        REFERENCES workflows (workflow_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- One request to replay many executions. schema_version is NULL when each one runs on the version
-- it had.
CREATE TABLE replay_batches (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    batch_id        VARCHAR(36)     NOT NULL,
    schema_id       VARCHAR(128)    NOT NULL,
    schema_version  INT,
    from_node       VARCHAR(128)    NOT NULL DEFAULT '',
    from_failed     BOOLEAN         NOT NULL DEFAULT FALSE,
    input_ref       VARCHAR(512),
    state           ENUM('running', 'finished', 'cancelled') NOT NULL DEFAULT 'running',
    created_at      DATETIME(6)     NOT NULL,
    ended_at        DATETIME(6),

    CONSTRAINT uq_replay_batches_batch_id UNIQUE (batch_id),
    INDEX idx_replay_batches_state (state, ended_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE replay_batch_kept_steps (
    batch_id    VARCHAR(36)     NOT NULL,
    node_id     VARCHAR(128)    NOT NULL,

    PRIMARY KEY (batch_id, node_id),
    CONSTRAINT fk_replay_kept_batch FOREIGN KEY (batch_id)
        REFERENCES replay_batches (batch_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE replay_batch_items (
    batch_id            VARCHAR(36)     NOT NULL,
    position            INT UNSIGNED    NOT NULL,
    source_workflow_id  VARCHAR(36)     NOT NULL,
    state               ENUM('pending', 'claimed', 'started', 'skipped', 'cancelled')
                                        NOT NULL DEFAULT 'pending',
    workflow_id         VARCHAR(36),
    reason              VARCHAR(500)    NOT NULL DEFAULT '',
    claimed_at          DATETIME(6),

    PRIMARY KEY (batch_id, position),
    CONSTRAINT uq_replay_items_source UNIQUE (batch_id, source_workflow_id),
    INDEX idx_replay_items_state (batch_id, state, position),
    CONSTRAINT fk_replay_item_batch FOREIGN KEY (batch_id)
        REFERENCES replay_batches (batch_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- ADR-0080: run a past execution again.

ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'replay:input';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'replay:start';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'replay:result';

-- The version of the schema an execution started with. NULL on executions from before this column.
ALTER TABLE workflows ADD COLUMN schema_version INT;

-- The source has no foreign key, because it can be deleted before its replay.
CREATE TABLE execution_replays (
    workflow_id         VARCHAR(36)     PRIMARY KEY
        REFERENCES workflows (workflow_id) ON DELETE CASCADE,
    source_workflow_id  VARCHAR(36)     NOT NULL
);

CREATE INDEX idx_replays_source ON execution_replays (source_workflow_id);

CREATE TYPE replay_batch_state AS ENUM ('running', 'finished', 'cancelled');
CREATE TYPE replay_item_state AS ENUM ('pending', 'claimed', 'started', 'skipped', 'cancelled');

-- One request to replay many executions. schema_version is NULL when each one runs on the version
-- it had.
CREATE TABLE replay_batches (
    id              BIGSERIAL           PRIMARY KEY,
    batch_id        VARCHAR(36)         NOT NULL UNIQUE,
    schema_id       VARCHAR(128)        NOT NULL,
    schema_version  INT,
    from_node       VARCHAR(128)        NOT NULL DEFAULT '',
    from_failed     BOOLEAN             NOT NULL DEFAULT FALSE,
    input_ref       VARCHAR(512),
    state           replay_batch_state  NOT NULL DEFAULT 'running',
    created_at      TIMESTAMPTZ         NOT NULL,
    ended_at        TIMESTAMPTZ
);

CREATE INDEX idx_replay_batches_state ON replay_batches (state, ended_at);

CREATE TABLE replay_batch_kept_steps (
    batch_id    VARCHAR(36)     NOT NULL
        REFERENCES replay_batches (batch_id) ON DELETE CASCADE,
    node_id     VARCHAR(128)    NOT NULL,

    PRIMARY KEY (batch_id, node_id)
);

CREATE TABLE replay_batch_items (
    batch_id            VARCHAR(36)         NOT NULL
        REFERENCES replay_batches (batch_id) ON DELETE CASCADE,
    position            INT                 NOT NULL,
    source_workflow_id  VARCHAR(36)         NOT NULL,
    state               replay_item_state   NOT NULL DEFAULT 'pending',
    workflow_id         VARCHAR(36),
    reason              VARCHAR(500)        NOT NULL DEFAULT '',
    claimed_at          TIMESTAMPTZ,

    PRIMARY KEY (batch_id, position),
    CONSTRAINT uq_replay_items_source UNIQUE (batch_id, source_workflow_id)
);

CREATE INDEX idx_replay_items_state ON replay_batch_items (batch_id, state, position);

-- #103: durable signals (async function results, resolved awakeables) for a workflow, so they
-- reach the replica that runs it whichever replica received the HTTP request.

CREATE TABLE workflow_signals (
    id           BIGSERIAL    PRIMARY KEY,
    signal_key   VARCHAR(512) NOT NULL UNIQUE,
    workflow_id  VARCHAR(64)  NOT NULL,
    kind         VARCHAR(64)  NOT NULL,
    payload      JSONB        NOT NULL,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    delivered_at TIMESTAMPTZ
);

CREATE INDEX idx_workflow_signals_pending ON workflow_signals (id) WHERE delivered_at IS NULL;
CREATE INDEX idx_workflow_signals_workflow ON workflow_signals (workflow_id);

DROP TABLE replay_batch_items;
DROP TABLE replay_batch_kept_steps;
DROP TABLE replay_batches;
DROP TABLE execution_replays;
ALTER TABLE workflows DROP COLUMN schema_version;
DELETE FROM journal_entries WHERE entry_type IN ('replay:input', 'replay:start', 'replay:result');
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
        'foreach:iteration:completed', 'foreach:completed'
    ) NOT NULL;

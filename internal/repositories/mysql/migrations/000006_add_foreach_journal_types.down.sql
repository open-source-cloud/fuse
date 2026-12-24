DELETE FROM journal_entries WHERE entry_type IN (
        'foreach:started', 'foreach:iteration:started',
        'foreach:iteration:completed', 'foreach:completed'
);
ALTER TABLE journal_entries
    MODIFY entry_type ENUM(
        'step:started', 'step:completed',
        'step:failed', 'step:retrying',
        'step:manual-retry', 'thread:created',
        'thread:finished', 'state:changed',
        'sleep:started', 'sleep:completed',
        'awakeable:created', 'awakeable:resolved',
        'subworkflow:started', 'subworkflow:completed'
    ) NOT NULL;

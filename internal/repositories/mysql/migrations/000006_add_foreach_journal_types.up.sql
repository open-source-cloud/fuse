-- The engine records loops (system/foreach) in the journal; without these values every entry
-- from the first loop on is refused.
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

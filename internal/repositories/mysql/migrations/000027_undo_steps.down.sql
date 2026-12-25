DROP TABLE execution_trace_undos;
DELETE FROM journal_entries WHERE entry_type IN (
    'undo:begun', 'undo:started', 'undo:accepted', 'undo:retrying',
    'undo:completed', 'undo:failed', 'undo:skipped');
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

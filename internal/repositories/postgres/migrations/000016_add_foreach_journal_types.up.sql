-- The engine records loops (system/foreach) in the journal; without these values every entry
-- from the first loop on is refused.
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'foreach:started';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'foreach:iteration:started';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'foreach:iteration:completed';
ALTER TYPE journal_entry_type ADD VALUE IF NOT EXISTS 'foreach:completed';

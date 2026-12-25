-- Nodes act only on a notice of an open workflow that no node owns. All others were sent for nothing, and
-- a commit that sends one waits for the lock that all such commits share.
DROP TRIGGER trg_workflow_state ON workflows;

CREATE TRIGGER trg_workflow_state
    AFTER INSERT OR UPDATE OF state, claimed_by ON workflows
    FOR EACH ROW
    WHEN (NEW.claimed_by IS NULL AND NEW.state IN ('running', 'sleeping'))
    EXECUTE FUNCTION notify_workflow_change();

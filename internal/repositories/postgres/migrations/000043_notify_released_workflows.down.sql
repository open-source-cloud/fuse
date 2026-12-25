DROP TRIGGER trg_workflow_state ON workflows;

CREATE TRIGGER trg_workflow_state
    AFTER INSERT OR UPDATE OF state, claimed_by ON workflows
    FOR EACH ROW EXECUTE FUNCTION notify_workflow_change();

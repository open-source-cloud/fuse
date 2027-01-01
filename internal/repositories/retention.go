package repositories

import (
	"context"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// ExpiredExecution is an ended execution whose period, to be archived or deleted, passed.
type ExpiredExecution struct {
	// RowID orders the executions, so a caller can page through them.
	RowID      int64
	WorkflowID string
}

// RetentionRepository deletes executions that ended long ago (ADR-0056).
//
// An execution is expired when it finished, failed or was cancelled, nothing touched it for the
// retention period, its parent is gone or expired too, and none of its sub-workflows is open.
type RetentionRepository interface {
	// FindExpired returns up to limit expired executions with a RowID above afterRowID, in order.
	FindExpired(retention time.Duration, afterRowID int64, limit int) ([]ExpiredExecution, error)
	// Delete removes an execution with everything stored about it. It returns false, changing
	// nothing, when the execution is not expired (any more) or another replica is deleting it.
	Delete(workflowID string, retention time.Duration) (bool, error)
	// FindUnarchived returns, in the same way, ended executions that nothing touched for the period and
	// that have journal entries in the database.
	FindUnarchived(after time.Duration, afterRowID int64, limit int) ([]ExpiredExecution, error)
	// Archive moves the journal of an ended execution to the object store (ADR-0117), where the
	// JournalRepository still finds it. It returns false, changing nothing, when there is nothing to move,
	// the execution is not that old (any more) or another replica has it.
	Archive(workflowID string, after time.Duration) (bool, error)
	// DeleteReplayBatches removes the batches of replays that ended before the retention period, and
	// returns how many. The executions they started expire on their own.
	DeleteReplayBatches(retention time.Duration) (int, error)
}

// DeleteExecutionObjects removes the stored payloads of an execution and of its awakeables, and the
// temporary files its nodes passed to each other (ADR-0090).
func DeleteExecutionObjects(ctx context.Context, store objectstore.ObjectStore, workflowID string, awakeableIDs []string) error {
	prefixes := make([]string, 0, 2+len(awakeableIDs))
	prefixes = append(prefixes, fmt.Sprintf("workflows/%s/", workflowID), fmt.Sprintf("files/tmp/%s/", workflowID))
	for _, id := range awakeableIDs {
		prefixes = append(prefixes, fmt.Sprintf("awakeables/%s/", id))
	}
	for _, prefix := range prefixes {
		if err := store.DeletePrefix(ctx, prefix); err != nil {
			return err
		}
	}
	return nil
}

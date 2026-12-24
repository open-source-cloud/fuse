package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/approval"
)

// ErrApprovalNotFound is returned when no approval matches.
var ErrApprovalNotFound = errors.New("approval not found")

// ApprovalRepository stores human approvals (ADR-0046). Decide and Expire are atomic: only one
// call ever takes an approval out of the pending status.
type ApprovalRepository interface {
	// Create stores a new approval. It returns false, changing nothing, when the same node
	// execution already has one.
	Create(a *approval.Approval) (bool, error)
	// FindByExec returns the approval created by a node execution.
	FindByExec(workflowID, execID string) (*approval.Approval, error)
	// FindByWorkflow returns every approval of a workflow, oldest first.
	FindByWorkflow(workflowID string) ([]*approval.Approval, error)
	// FindByTokenHash returns the approval a link belongs to and the position of its recipient.
	FindByTokenHash(hash string) (*approval.Approval, int, error)
	// SetToken replaces the token hash of a recipient, so older links to them stop working.
	SetToken(approvalID string, position int, hash string) error
	// RecordDelivery stores when a recipient was notified, or why it failed.
	RecordDelivery(approvalID string, position int, notifiedAt *time.Time, failure string) error
	// Decide records the answer of a recipient. It returns false when the approval was already
	// answered or its deadline passed.
	Decide(approvalID string, position int, status approval.Status, comment string, at time.Time) (bool, error)
	// Expire closes a pending approval whose deadline passed. It returns false otherwise.
	Expire(approvalID string, at time.Time) (bool, error)
}

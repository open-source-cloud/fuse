package repositories

import (
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/approval"
)

// MemoryApprovalRepository is the in-memory ApprovalRepository.
type MemoryApprovalRepository struct {
	mu        sync.RWMutex
	approvals []*approval.Approval
}

// compile-time assertion.
var _ ApprovalRepository = (*MemoryApprovalRepository)(nil)

// NewMemoryApprovalRepository creates a new in-memory ApprovalRepository.
func NewMemoryApprovalRepository() *MemoryApprovalRepository {
	return &MemoryApprovalRepository{}
}

// Create stores a copy of the approval, unless the node execution already has one.
func (r *MemoryApprovalRepository) Create(a *approval.Approval) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.approvals {
		if existing.WorkflowID == a.WorkflowID && existing.ExecID == a.ExecID {
			return false, nil
		}
	}
	r.approvals = append(r.approvals, a.Clone())
	return true, nil
}

// FindByExec returns a copy of the approval created by a node execution.
func (r *MemoryApprovalRepository) FindByExec(workflowID, execID string) (*approval.Approval, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, a := range r.approvals {
		if a.WorkflowID.String() == workflowID && a.ExecID.String() == execID {
			return a.Clone(), nil
		}
	}
	return nil, ErrApprovalNotFound
}

// FindByWorkflow returns copies of a workflow's approvals, oldest first.
func (r *MemoryApprovalRepository) FindByWorkflow(workflowID string) ([]*approval.Approval, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*approval.Approval, 0)
	for _, a := range r.approvals {
		if a.WorkflowID.String() == workflowID {
			found = append(found, a.Clone())
		}
	}
	return found, nil
}

// FindByTokenHash returns the approval a link belongs to.
func (r *MemoryApprovalRepository) FindByTokenHash(hash string) (*approval.Approval, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if hash == "" {
		return nil, 0, ErrApprovalNotFound
	}
	for _, a := range r.approvals {
		for _, recipient := range a.Recipients {
			if recipient.TokenHash == hash {
				return a.Clone(), recipient.Position, nil
			}
		}
	}
	return nil, 0, ErrApprovalNotFound
}

// SetToken replaces the token hash of a recipient.
func (r *MemoryApprovalRepository) SetToken(approvalID string, position int, hash string) error {
	return r.updateRecipient(approvalID, position, func(rec *approval.Recipient) { rec.TokenHash = hash })
}

// RecordDelivery stores the outcome of notifying a recipient.
func (r *MemoryApprovalRepository) RecordDelivery(approvalID string, position int, notifiedAt *time.Time, failure string) error {
	return r.updateRecipient(approvalID, position, func(rec *approval.Recipient) {
		rec.NotifiedAt = notifiedAt
		rec.Error = failure
	})
}

// Decide records an answer if the approval is still open.
func (r *MemoryApprovalRepository) Decide(approvalID string, position int, status approval.Status, comment string, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.find(approvalID)
	if a == nil || !a.Pending(at) {
		return false, nil
	}
	a.Status, a.Comment, a.DecidedAt, a.DecidedBy = status, comment, &at, &position
	return true, nil
}

// Expire closes the approval if its deadline passed without an answer.
func (r *MemoryApprovalRepository) Expire(approvalID string, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.find(approvalID)
	if a == nil || a.Status != approval.StatusPending || at.Before(a.ExpiresAt) {
		return false, nil
	}
	a.Status, a.DecidedAt = approval.StatusExpired, &at
	return true, nil
}

func (r *MemoryApprovalRepository) updateRecipient(approvalID string, position int, update func(*approval.Recipient)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.find(approvalID); a != nil {
		if rec := a.RecipientAt(position); rec != nil {
			update(rec)
			return nil
		}
	}
	return ErrApprovalNotFound
}

// find returns the stored approval. The caller holds the lock.
func (r *MemoryApprovalRepository) find(approvalID string) *approval.Approval {
	for _, a := range r.approvals {
		if a.ID == approvalID {
			return a
		}
	}
	return nil
}

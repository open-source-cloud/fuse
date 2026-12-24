package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ApprovalRepository is a PostgreSQL-backed ApprovalRepository (ADR-0046).
type ApprovalRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.ApprovalRepository = (*ApprovalRepository)(nil)

// NewApprovalRepository creates a new PostgreSQL-backed ApprovalRepository.
func NewApprovalRepository(pool *pgxpool.Pool) *ApprovalRepository {
	return &ApprovalRepository{pool: pool}
}

const approvalColumns = `a.approval_id, a.workflow_id, a.exec_id, a.title, a.message, a.language,
	a.fail_on_reject, a.status, a.created_at, a.expires_at, a.decided_at, a.decided_by, a.comment`

// Create stores an approval and its recipients, unless the node execution already has one.
func (r *ApprovalRepository) Create(a *approval.Approval) (bool, error) {
	ctx := context.Background()
	created := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO approvals (approval_id, workflow_id, exec_id, title, message, language,
				fail_on_reject, status, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (workflow_id, exec_id) DO NOTHING
		`, a.ID, a.WorkflowID.String(), a.ExecID.String(), a.Title, a.Message, a.Language,
			a.FailOnReject, string(a.Status), a.CreatedAt.UTC(), a.ExpiresAt.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		created = true
		for _, rec := range a.Recipients {
			if _, err := tx.Exec(ctx, `
				INSERT INTO approval_recipients (approval_id, position, channel, address, name)
				VALUES ($1, $2, $3, $4, $5)
			`, a.ID, rec.Position, string(rec.Channel), rec.Address, rec.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("postgres/approval: create: %w", err)
	}
	return created, nil
}

// FindByExec returns the approval created by a node execution.
func (r *ApprovalRepository) FindByExec(workflowID, execID string) (*approval.Approval, error) {
	found, err := r.find(`WHERE a.workflow_id = $1 AND a.exec_id = $2`, workflowID, execID)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, repositories.ErrApprovalNotFound
	}
	return found[0], nil
}

// FindByWorkflow returns every approval of a workflow, oldest first.
func (r *ApprovalRepository) FindByWorkflow(workflowID string) ([]*approval.Approval, error) {
	return r.find(`WHERE a.workflow_id = $1`, workflowID)
}

// FindByTokenHash returns the approval a link belongs to and the position of its recipient.
func (r *ApprovalRepository) FindByTokenHash(hash string) (*approval.Approval, int, error) {
	found, err := r.find(`WHERE a.approval_id = (SELECT t.approval_id FROM approval_recipients t WHERE t.token_hash = $1)`, hash)
	if err != nil {
		return nil, 0, err
	}
	for _, a := range found {
		for _, rec := range a.Recipients {
			if rec.TokenHash == hash {
				return a, rec.Position, nil
			}
		}
	}
	return nil, 0, repositories.ErrApprovalNotFound
}

// SetToken replaces the token hash of a recipient.
func (r *ApprovalRepository) SetToken(approvalID string, position int, hash string) error {
	_, err := r.exec("set token", `
		UPDATE approval_recipients SET token_hash = $1 WHERE approval_id = $2 AND position = $3
	`, hash, approvalID, position)
	return err
}

// RecordDelivery stores when a recipient was notified, or why it failed.
func (r *ApprovalRepository) RecordDelivery(approvalID string, position int, notifiedAt *time.Time, failure string) error {
	_, err := r.exec("record delivery", `
		UPDATE approval_recipients SET notified_at = $1, error = $2 WHERE approval_id = $3 AND position = $4
	`, notifiedAt, failure, approvalID, position)
	return err
}

// Decide records an answer if the approval is still open.
func (r *ApprovalRepository) Decide(approvalID string, position int, status approval.Status, comment string, at time.Time) (bool, error) {
	n, err := r.exec("decide", `
		UPDATE approvals SET status = $1, comment = $2, decided_at = $3, decided_by = $4
		WHERE approval_id = $5 AND status = 'pending' AND expires_at > $6
	`, string(status), comment, at.UTC(), position, approvalID, at.UTC())
	return n == 1, err
}

// Expire closes the approval if its deadline passed without an answer.
func (r *ApprovalRepository) Expire(approvalID string, at time.Time) (bool, error) {
	n, err := r.exec("expire", `
		UPDATE approvals SET status = 'expired', decided_at = $1
		WHERE approval_id = $2 AND status = 'pending' AND expires_at <= $3
	`, at.UTC(), approvalID, at.UTC())
	return n == 1, err
}

func (r *ApprovalRepository) exec(op, query string, args ...any) (int64, error) {
	tag, err := r.pool.Exec(context.Background(), query, args...)
	if err != nil {
		return 0, fmt.Errorf("postgres/approval: %s: %w", op, err)
	}
	return tag.RowsAffected(), nil
}

// find loads the matching approvals with their recipients in one query, oldest first.
func (r *ApprovalRepository) find(where string, args ...any) ([]*approval.Approval, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT `+approvalColumns+`,
			p.position, p.channel, p.address, p.name, COALESCE(p.token_hash, ''), p.notified_at, p.error
		FROM approvals a
		JOIN approval_recipients p ON p.approval_id = a.approval_id
		`+where+`
		ORDER BY a.id, p.position`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/approval: find: %w", err)
	}
	defer rows.Close()

	found := make([]*approval.Approval, 0)
	for rows.Next() {
		var (
			a                  approval.Approval
			rec                approval.Recipient
			workflowID, execID string
			status, channel    string
		)
		if err := rows.Scan(
			&a.ID, &workflowID, &execID, &a.Title, &a.Message, &a.Language, &a.FailOnReject, &status,
			&a.CreatedAt, &a.ExpiresAt, &a.DecidedAt, &a.DecidedBy, &a.Comment,
			&rec.Position, &channel, &rec.Address, &rec.Name, &rec.TokenHash, &rec.NotifiedAt, &rec.Error,
		); err != nil {
			return nil, fmt.Errorf("postgres/approval: scan: %w", err)
		}
		if len(found) == 0 || found[len(found)-1].ID != a.ID {
			a.WorkflowID, a.ExecID, a.Status = workflow.ID(workflowID), workflow.ExecID(execID), approval.Status(status)
			a.CreatedAt, a.ExpiresAt, a.DecidedAt = a.CreatedAt.UTC(), a.ExpiresAt.UTC(), utc(a.DecidedAt)
			found = append(found, &a)
		}
		rec.Channel, rec.NotifiedAt = approval.Channel(channel), utc(rec.NotifiedAt)
		last := found[len(found)-1]
		last.Recipients = append(last.Recipients, rec)
	}
	return found, rows.Err()
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

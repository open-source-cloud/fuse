package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ApprovalRepository is a MySQL-backed ApprovalRepository (ADR-0046).
type ApprovalRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.ApprovalRepository = (*ApprovalRepository)(nil)

// NewApprovalRepository creates a new MySQL-backed ApprovalRepository.
func NewApprovalRepository(db *sql.DB) *ApprovalRepository {
	return &ApprovalRepository{db: db}
}

const approvalColumns = `a.approval_id, a.workflow_id, a.exec_id, a.title, a.message, a.language,
	a.fail_on_reject, a.status, a.created_at, a.expires_at, a.decided_at, a.decided_by, a.comment`

// Create stores an approval and its recipients, unless the node execution already has one.
func (r *ApprovalRepository) Create(a *approval.Approval) (bool, error) {
	ctx := context.Background()
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO approvals (approval_id, workflow_id, exec_id, title, message, language,
				fail_on_reject, status, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, a.ID, a.WorkflowID.String(), a.ExecID.String(), a.Title, a.Message, a.Language,
			a.FailOnReject, string(a.Status), a.CreatedAt.UTC(), a.ExpiresAt.UTC()); err != nil {
			return err
		}
		for _, rec := range a.Recipients {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO approval_recipients (approval_id, position, channel, address, name)
				VALUES (?, ?, ?, ?, ?)
			`, a.ID, rec.Position, string(rec.Channel), rec.Address, rec.Name); err != nil {
				return err
			}
		}
		return nil
	})
	var mysqlErr *driver.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == errDuplicateEntry {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mysql/approval: create: %w", err)
	}
	return true, nil
}

// FindByExec returns the approval created by a node execution.
func (r *ApprovalRepository) FindByExec(workflowID, execID string) (*approval.Approval, error) {
	found, err := r.find(`WHERE a.workflow_id = ? AND a.exec_id = ?`, workflowID, execID)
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
	return r.find(`WHERE a.workflow_id = ?`, workflowID)
}

// FindByTokenHash returns the approval a link belongs to and the position of its recipient.
func (r *ApprovalRepository) FindByTokenHash(hash string) (*approval.Approval, int, error) {
	found, err := r.find(`WHERE a.approval_id = (SELECT t.approval_id FROM approval_recipients t WHERE t.token_hash = ?)`, hash)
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
		UPDATE approval_recipients SET token_hash = ? WHERE approval_id = ? AND position = ?
	`, hash, approvalID, position)
	return err
}

// RecordDelivery stores when a recipient was notified, or why it failed.
func (r *ApprovalRepository) RecordDelivery(approvalID string, position int, notifiedAt *time.Time, failure string) error {
	_, err := r.exec("record delivery", `
		UPDATE approval_recipients SET notified_at = ?, error = ? WHERE approval_id = ? AND position = ?
	`, notifiedAt, failure, approvalID, position)
	return err
}

// Decide records an answer if the approval is still open.
func (r *ApprovalRepository) Decide(approvalID string, position int, status approval.Status, comment string, at time.Time) (bool, error) {
	n, err := r.exec("decide", `
		UPDATE approvals SET status = ?, comment = ?, decided_at = ?, decided_by = ?
		WHERE approval_id = ? AND status = 'pending' AND expires_at > ?
	`, string(status), comment, at.UTC(), position, approvalID, at.UTC())
	return n == 1, err
}

// Expire closes the approval if its deadline passed without an answer.
func (r *ApprovalRepository) Expire(approvalID string, at time.Time) (bool, error) {
	n, err := r.exec("expire", `
		UPDATE approvals SET status = 'expired', decided_at = ?
		WHERE approval_id = ? AND status = 'pending' AND expires_at <= ?
	`, at.UTC(), approvalID, at.UTC())
	return n == 1, err
}

func (r *ApprovalRepository) exec(op, query string, args ...any) (int64, error) {
	res, err := r.db.ExecContext(context.Background(), query, args...)
	if err != nil {
		return 0, fmt.Errorf("mysql/approval: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("mysql/approval: %s: %w", op, err)
	}
	return n, nil
}

// find loads the matching approvals with their recipients in one query, oldest first.
func (r *ApprovalRepository) find(where string, args ...any) ([]*approval.Approval, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT `+approvalColumns+`,
			p.position, p.channel, p.address, p.name, COALESCE(p.token_hash, ''), p.notified_at, p.error
		FROM approvals a
		JOIN approval_recipients p ON p.approval_id = a.approval_id
		`+where+`
		ORDER BY a.id, p.position`, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/approval: find: %w", err)
	}
	defer func() { _ = rows.Close() }()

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
			return nil, fmt.Errorf("mysql/approval: scan: %w", err)
		}
		if len(found) == 0 || found[len(found)-1].ID != a.ID {
			a.WorkflowID, a.ExecID, a.Status = workflow.ID(workflowID), workflow.ExecID(execID), approval.Status(status)
			found = append(found, &a)
		}
		rec.Channel = approval.Channel(channel)
		last := found[len(found)-1]
		last.Recipients = append(last.Recipients, rec)
	}
	return found, rows.Err()
}

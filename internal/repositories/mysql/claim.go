package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// ClaimRepository implements ClaimRepository backed by MySQL.
type ClaimRepository struct {
	db           *sql.DB
	leaseTimeout time.Duration
}

// NewClaimRepository creates a new MySQL-backed ClaimRepository.
// leaseTimeout controls how long a node may hold a claim before it is considered stale.
func NewClaimRepository(db *sql.DB, leaseTimeout time.Duration) repositories.ClaimRepository {
	return &ClaimRepository{db: db, leaseTimeout: leaseTimeout}
}

// ClaimWorkflows atomically claims unclaimed or lease-expired workflows for the given node.
// MySQL has no UPDATE ... RETURNING, so the rows are locked with SELECT ... FOR UPDATE SKIP LOCKED
// and updated in the same transaction.
func (r *ClaimRepository) ClaimWorkflows(nodeID string, limit int) ([]repositories.ClaimedWorkflow, error) {
	ctx := context.Background()

	var claimed []repositories.ClaimedWorkflow
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		ids, candidates, err := r.lockCandidates(ctx, tx, nodeID, limit)
		if err != nil || len(ids) == 0 {
			claimed = nil
			return err
		}

		args := append([]any{nodeID}, ids...)
		//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflows
			SET claimed_by = ?, claimed_at = NOW(6), updated_at = NOW(6)
			WHERE id IN (`+inPlaceholders(len(ids))+`)
		`, args...); err != nil {
			return fmt.Errorf("mysql/claim: claim: %w", err)
		}
		claimed = candidates
		return nil
	})
	return claimed, err
}

// lockCandidates selects and row-locks claimable workflows, skipping rows other nodes hold.
//
// A sweep may claim:
//   - an unclaimed running/sleeping workflow;
//   - an unclaimed untriggered workflow older than the lease. A fresh one belongs to the node
//     that just created it and is about to claim it; taking it in that window made the
//     creator bow out while the sweeping node's trigger could still be lost (#89);
//   - another node's workflow whose lease expired, when that node stopped sending heartbeats.
//     The claim itself is not renewed, so its age alone says nothing about a live owner;
//   - this node's own untriggered workflow whose claim is older than the lease: the trigger
//     that should have started it was lost, so the sweep re-sends it (a running instance
//     ignores the duplicate spawn).
//
// A workflow that waits for a concurrency slot (ADR-0084) or for the end of its debounce (ADR-0094) is
// left to the queue.
//
// The index is fixed because MySQL, to spare the sort, can pick a plan that reads every ended workflow
// too: with a million of them each sweep took a second or more, on every node.
func (r *ClaimRepository) lockCandidates(ctx context.Context, tx *sql.Tx, nodeID string, limit int) ([]any, []repositories.ClaimedWorkflow, error) {
	lease := r.leaseTimeout.Microseconds()
	rows, err := tx.QueryContext(ctx, `
		SELECT id, workflow_id, schema_id, state FROM workflows FORCE INDEX (idx_workflows_state)
		WHERE state IN ('untriggered', 'running', 'sleeping')
		  AND NOT EXISTS (
		      SELECT 1 FROM concurrency_slots s
		      WHERE s.workflow_id = workflows.workflow_id AND s.acquired_at IS NULL)
		  AND NOT EXISTS (
		      SELECT 1 FROM debounce_windows d
		      WHERE d.workflow_id = workflows.workflow_id AND d.is_open)
		  AND (
		        (claimed_by IS NULL
		         AND (state <> 'untriggered' OR created_at < NOW(6) - INTERVAL ? MICROSECOND))
		     OR (claimed_by IS NOT NULL AND claimed_by <> ?
		         AND claimed_at < NOW(6) - INTERVAL ? MICROSECOND
		         AND claimed_by NOT IN (
		             SELECT node_id FROM node_heartbeats
		             WHERE last_seen >= NOW(6) - INTERVAL ? MICROSECOND))
		     OR (claimed_by = ? AND state = 'untriggered'
		         AND claimed_at < NOW(6) - INTERVAL ? MICROSECOND)
		  )
		ORDER BY id
		LIMIT ?
		FOR UPDATE OF workflows SKIP LOCKED
	`, lease, nodeID, lease, lease, nodeID, lease, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql/claim: select candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var (
		ids        []any
		candidates []repositories.ClaimedWorkflow
	)
	for rows.Next() {
		var id uint64
		var cw repositories.ClaimedWorkflow
		if err := rows.Scan(&id, &cw.WorkflowID, &cw.SchemaID, &cw.State); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		candidates = append(candidates, cw)
	}
	return ids, candidates, rows.Err()
}

// ClaimWorkflow atomically claims a single workflow for nodeID. It succeeds when the workflow is
// unclaimed, already claimed by this node, or the previous owner's lease has expired and that owner
// stopped sending heartbeats; it returns false when another live node holds the claim (ADR-0018).
func (r *ClaimRepository) ClaimWorkflow(nodeID, workflowID string) (bool, error) {
	ctx := context.Background()
	lease := r.leaseTimeout.Microseconds()
	res, err := r.db.ExecContext(ctx, `
		UPDATE workflows
		SET claimed_by = ?, claimed_at = NOW(6), updated_at = NOW(6)
		WHERE workflow_id = ?
		  AND (claimed_by IS NULL
		       OR claimed_by = ?
		       OR (claimed_at < NOW(6) - INTERVAL ? MICROSECOND
		           AND claimed_by NOT IN (
		               SELECT node_id FROM node_heartbeats
		               WHERE last_seen >= NOW(6) - INTERVAL ? MICROSECOND)))
	`, nodeID, workflowID, nodeID, lease, lease)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// OpenWorkflows returns the running and sleeping workflows that the node claimed.
func (r *ClaimRepository) OpenWorkflows(nodeID string) ([]string, error) {
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT workflow_id FROM workflows
		WHERE claimed_by = ? AND state IN ('running', 'sleeping')
	`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("mysql/claim: open workflows: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("mysql/claim: scan open workflow: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ReleaseWorkflows releases all workflows claimed by the given node. updated_at of an ended workflow
// stays, because its retention period counts from there (ADR-0056).
func (r *ClaimRepository) ReleaseWorkflows(nodeID string) error {
	ctx := context.Background()
	_, err := r.db.ExecContext(ctx, `
		UPDATE workflows
		SET claimed_by = NULL, claimed_at = NULL,
		    updated_at = IF(state IN ('finished', 'error', 'cancelled'), updated_at, NOW(6))
		WHERE claimed_by = ?
	`, nodeID)
	return err
}

// Heartbeat upserts the node's heartbeat record.
func (r *ClaimRepository) Heartbeat(nodeID string, host string, port int) error {
	ctx := context.Background()
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO node_heartbeats (node_id, host, port, started_at, last_seen)
		VALUES (?, ?, ?, NOW(6), NOW(6)) AS new
		ON DUPLICATE KEY UPDATE last_seen = NOW(6), host = new.host, port = new.port
	`, nodeID, host, port)
	return err
}

// LiveNodes returns where to reach the nodes that sent a heartbeat within timeout.
func (r *ClaimRepository) LiveNodes(timeout time.Duration) ([]repositories.NodeAddress, error) {
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT host, port FROM node_heartbeats
		WHERE port > 0 AND last_seen >= NOW(6) - INTERVAL ? MICROSECOND
	`, timeout.Microseconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var nodes []repositories.NodeAddress
	for rows.Next() {
		var node repositories.NodeAddress
		if scanErr := rows.Scan(&node.Host, &node.Port); scanErr != nil {
			return nil, scanErr
		}
		nodes = append(nodes, node)
	}
	return nodes, rows.Err()
}

// FindStaleNodes returns node IDs whose last heartbeat is older than the given timeout.
func (r *ClaimRepository) FindStaleNodes(timeout time.Duration) ([]string, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx, `
		SELECT node_id FROM node_heartbeats
		WHERE last_seen < NOW(6) - INTERVAL ? MICROSECOND
	`, timeout.Microseconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var stale []string
	for rows.Next() {
		var nodeID string
		if scanErr := rows.Scan(&nodeID); scanErr != nil {
			return nil, scanErr
		}
		stale = append(stale, nodeID)
	}
	return stale, rows.Err()
}

// ReassignFromStaleNodes releases workflows claimed by stale nodes.
func (r *ClaimRepository) ReassignFromStaleNodes(staleNodeIDs []string) (int, error) {
	if len(staleNodeIDs) == 0 {
		return 0, nil
	}
	ctx := context.Background()

	args := make([]any, len(staleNodeIDs))
	for i, id := range staleNodeIDs {
		args[i] = id
	}
	//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
	res, err := r.db.ExecContext(ctx, `
		UPDATE workflows
		SET claimed_by = NULL, claimed_at = NULL, updated_at = NOW(6)
		WHERE claimed_by IN (`+inPlaceholders(len(args))+`)
		  AND state IN ('running', 'sleeping')
	`, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// RemoveNodes deletes the heartbeat records of nodes that are gone.
func (r *ClaimRepository) RemoveNodes(nodeIDs []string) error {
	if len(nodeIDs) == 0 {
		return nil
	}
	args := make([]any, len(nodeIDs))
	for i, id := range nodeIDs {
		args[i] = id
	}
	//nolint:gosec // only "?" placeholders are concatenated; values are bound as args
	_, err := r.db.ExecContext(context.Background(),
		`DELETE FROM node_heartbeats WHERE node_id IN (`+inPlaceholders(len(args))+`)`, args...)
	return err
}

// CanIdle reports whether nodeID is the only registered node and no workflow is open.
func (r *ClaimRepository) CanIdle(nodeID string) (bool, error) {
	var idle bool
	err := r.db.QueryRowContext(context.Background(), `
		SELECT NOT EXISTS (SELECT 1 FROM node_heartbeats WHERE node_id <> ?)
		   AND NOT EXISTS (SELECT 1 FROM workflows WHERE state IN ('untriggered', 'running', 'sleeping'))
	`, nodeID).Scan(&idle)
	return idle, err
}

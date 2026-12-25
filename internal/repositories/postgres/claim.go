package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// ClaimRepository implements ClaimRepository backed by PostgreSQL.
type ClaimRepository struct {
	pool         *pgxpool.Pool
	leaseTimeout time.Duration
}

// NewClaimRepository creates a new PostgreSQL-backed ClaimRepository.
// leaseTimeout controls how long a node may hold a claim before it is considered stale.
func NewClaimRepository(pool *pgxpool.Pool, leaseTimeout time.Duration) repositories.ClaimRepository {
	return &ClaimRepository{pool: pool, leaseTimeout: leaseTimeout}
}

// ClaimWorkflows atomically claims unclaimed or lease-expired workflows for the given node.
func (r *ClaimRepository) ClaimWorkflows(nodeID string, limit int) ([]repositories.ClaimedWorkflow, error) {
	ctx := context.Background()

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
	// A workflow that waits for a concurrency slot (ADR-0084) or for the end of its debounce (ADR-0094) is
	// left to the queue.
	rows, err := r.pool.Query(ctx, `
		UPDATE workflows
		SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
		WHERE id IN (
			SELECT id FROM workflows
			WHERE state IN ('untriggered', 'running', 'sleeping')
			  AND NOT EXISTS (
			      SELECT 1 FROM concurrency_slots s
			      WHERE s.workflow_id = workflows.workflow_id AND s.acquired_at IS NULL)
			  AND NOT EXISTS (
			      SELECT 1 FROM debounce_windows d
			      WHERE d.workflow_id = workflows.workflow_id AND d.is_open)
			  AND (
			        (claimed_by IS NULL
			         AND (state <> 'untriggered' OR created_at < NOW() - INTERVAL '1 second' * $3))
			     OR (claimed_by IS NOT NULL AND claimed_by != $1
			         AND claimed_at < NOW() - INTERVAL '1 second' * $3
			         AND NOT EXISTS (
			             SELECT 1 FROM node_heartbeats h
			             WHERE h.node_id = workflows.claimed_by
			               AND h.last_seen >= NOW() - INTERVAL '1 second' * $3))
			     OR (claimed_by = $1 AND state = 'untriggered'
			         AND claimed_at < NOW() - INTERVAL '1 second' * $3)
			  )
			ORDER BY id
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		)
		RETURNING workflow_id, schema_id, state::TEXT
	`, nodeID, limit, r.leaseTimeout.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var claimed []repositories.ClaimedWorkflow
	for rows.Next() {
		var cw repositories.ClaimedWorkflow
		if scanErr := rows.Scan(&cw.WorkflowID, &cw.SchemaID, &cw.State); scanErr != nil {
			return nil, scanErr
		}
		claimed = append(claimed, cw)
	}
	return claimed, rows.Err()
}

// ClaimWorkflow atomically claims a single workflow for nodeID. It succeeds when the workflow is
// unclaimed, already claimed by this node, or the previous owner's lease has expired and that owner
// stopped sending heartbeats; it returns false when another live node holds the claim. The owning node calls this on spawn so the sweep
// on other nodes cannot steal a workflow it is actively running (ADR-0018).
func (r *ClaimRepository) ClaimWorkflow(nodeID, workflowID string) (bool, error) {
	ctx := context.Background()
	tag, err := r.pool.Exec(ctx, `
		UPDATE workflows
		SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
		WHERE workflow_id = $2
		  AND (claimed_by IS NULL
		       OR claimed_by = $1
		       OR (claimed_at < NOW() - INTERVAL '1 second' * $3
		           AND NOT EXISTS (
		               SELECT 1 FROM node_heartbeats h
		               WHERE h.node_id = workflows.claimed_by
		                 AND h.last_seen >= NOW() - INTERVAL '1 second' * $3)))
	`, nodeID, workflowID, r.leaseTimeout.Seconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// OpenWorkflows returns the running and sleeping workflows that the node claimed.
func (r *ClaimRepository) OpenWorkflows(nodeID string) ([]string, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT workflow_id FROM workflows
		WHERE claimed_by = $1 AND state IN ('running', 'sleeping')
	`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("postgres/claim: open workflows: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("postgres/claim: open workflows: %w", err)
	}
	return ids, nil
}

// ReleaseWorkflows releases all workflows claimed by the given node. updated_at of an ended workflow
// stays, because its retention period counts from there (ADR-0056).
func (r *ClaimRepository) ReleaseWorkflows(nodeID string) error {
	ctx := context.Background()
	_, err := r.pool.Exec(ctx, `
		UPDATE workflows
		SET claimed_by = NULL, claimed_at = NULL,
		    updated_at = CASE WHEN state IN ('finished', 'error', 'cancelled') THEN updated_at ELSE NOW() END
		WHERE claimed_by = $1
	`, nodeID)
	return err
}

// Heartbeat upserts the node's heartbeat record.
func (r *ClaimRepository) Heartbeat(nodeID string, host string, port int) error {
	ctx := context.Background()
	_, err := r.pool.Exec(ctx, `
		INSERT INTO node_heartbeats (node_id, host, port, started_at, last_seen)
		VALUES ($1, $2, $3, NOW(), NOW())
		ON CONFLICT (node_id) DO UPDATE SET last_seen = NOW(), host = $2, port = $3
	`, nodeID, host, port)
	return err
}

// LiveNodes returns where to reach the nodes that sent a heartbeat within timeout.
func (r *ClaimRepository) LiveNodes(timeout time.Duration) ([]repositories.NodeAddress, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT host, port FROM node_heartbeats
		WHERE port > 0 AND last_seen >= NOW() - INTERVAL '1 second' * $1
	`, timeout.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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
	rows, err := r.pool.Query(ctx, `
		SELECT node_id FROM node_heartbeats
		WHERE last_seen < NOW() - INTERVAL '1 second' * $1
	`, timeout.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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
	tag, err := r.pool.Exec(ctx, `
		UPDATE workflows
		SET claimed_by = NULL, claimed_at = NULL, updated_at = NOW()
		WHERE claimed_by = ANY($1)
		  AND state IN ('running', 'sleeping')
	`, staleNodeIDs)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// RemoveNodes deletes the heartbeat records of nodes that are gone.
func (r *ClaimRepository) RemoveNodes(nodeIDs []string) error {
	if len(nodeIDs) == 0 {
		return nil
	}
	_, err := r.pool.Exec(context.Background(), `DELETE FROM node_heartbeats WHERE node_id = ANY($1)`, nodeIDs)
	return err
}

// CanIdle reports whether nodeID is the only registered node and no workflow is open.
func (r *ClaimRepository) CanIdle(nodeID string) (bool, error) {
	var idle bool
	err := r.pool.QueryRow(context.Background(), `
		SELECT NOT EXISTS (SELECT 1 FROM node_heartbeats WHERE node_id <> $1)
		   AND NOT EXISTS (SELECT 1 FROM workflows WHERE state IN ('untriggered', 'running', 'sleeping'))
	`, nodeID).Scan(&idle)
	return idle, err
}

package mysql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// OrphanRepository implements OrphanRepository backed by MySQL.
type OrphanRepository struct {
	db *sql.DB
}

// NewOrphanRepository creates a new MySQL-backed OrphanRepository.
func NewOrphanRepository(db *sql.DB) repositories.OrphanRepository {
	return &OrphanRepository{db: db}
}

// KnownWorkflows returns those of the ids that have an execution.
func (r *OrphanRepository) KnownWorkflows(ids []string) ([]string, error) {
	return r.known(`SELECT workflow_id FROM workflows WHERE workflow_id IN `, ids)
}

// KnownAwakeables returns those of the ids that have an awakeable.
func (r *OrphanRepository) KnownAwakeables(ids []string) ([]string, error) {
	return r.known(`SELECT awakeable_id FROM awakeables WHERE awakeable_id IN `, ids)
}

func (r *OrphanRepository) known(query string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
	rows, err := r.db.QueryContext(context.Background(), query+"("+inPlaceholders(len(ids))+")", args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/orphans: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var known []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("mysql/orphans: scan: %w", err)
		}
		known = append(known, id)
	}
	return known, rows.Err()
}

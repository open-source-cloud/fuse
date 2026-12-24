package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// OrphanRepository implements OrphanRepository backed by PostgreSQL.
type OrphanRepository struct {
	pool *pgxpool.Pool
}

// NewOrphanRepository creates a new PostgreSQL-backed OrphanRepository.
func NewOrphanRepository(pool *pgxpool.Pool) repositories.OrphanRepository {
	return &OrphanRepository{pool: pool}
}

// KnownWorkflows returns those of the ids that have an execution.
func (r *OrphanRepository) KnownWorkflows(ids []string) ([]string, error) {
	return r.known(`SELECT workflow_id FROM workflows WHERE workflow_id = ANY($1)`, ids)
}

// KnownAwakeables returns those of the ids that have an awakeable.
func (r *OrphanRepository) KnownAwakeables(ids []string) ([]string, error) {
	return r.known(`SELECT awakeable_id FROM awakeables WHERE awakeable_id = ANY($1)`, ids)
}

func (r *OrphanRepository) known(query string, ids []string) ([]string, error) {
	rows, err := r.pool.Query(context.Background(), query, ids)
	if err != nil {
		return nil, fmt.Errorf("postgres/orphans: %w", err)
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("postgres/orphans: %w", err)
	}
	return known, nil
}

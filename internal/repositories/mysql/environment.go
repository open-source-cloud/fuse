package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// EnvironmentRepository is a MySQL-backed EnvironmentRepository (ADR-0031).
type EnvironmentRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.EnvironmentRepository = (*EnvironmentRepository)(nil)

// NewEnvironmentRepository creates a new MySQL-backed EnvironmentRepository.
func NewEnvironmentRepository(db *sql.DB) repositories.EnvironmentRepository {
	return &EnvironmentRepository{db: db}
}

// FindByID retrieves an environment by name.
func (r *EnvironmentRepository) FindByID(name string) (*workflow.Environment, error) {
	ctx := context.Background()

	var description string
	err := r.db.QueryRowContext(ctx,
		`SELECT description FROM environments WHERE name = ?`, name,
	).Scan(&description)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrEnvironmentNotFound
		}
		return nil, fmt.Errorf("mysql/environment: find by id: %w", err)
	}
	return workflow.NewEnvironment(name, description), nil
}

// FindAll retrieves all environments sorted by name.
func (r *EnvironmentRepository) FindAll() ([]*workflow.Environment, error) {
	ctx := context.Background()

	rows, err := r.db.QueryContext(ctx, `SELECT name, description FROM environments ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("mysql/environment: find all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	envs := make([]*workflow.Environment, 0)
	for rows.Next() {
		var name, description string
		if err := rows.Scan(&name, &description); err != nil {
			return nil, fmt.Errorf("mysql/environment: scan row: %w", err)
		}
		envs = append(envs, workflow.NewEnvironment(name, description))
	}
	return envs, rows.Err()
}

// Save upserts an environment.
func (r *EnvironmentRepository) Save(env *workflow.Environment) error {
	ctx := context.Background()

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO environments (name, description, created_at, updated_at)
		VALUES (?, ?, NOW(6), NOW(6)) AS new
		ON DUPLICATE KEY UPDATE
			description = new.description,
			updated_at = NOW(6)
	`, env.Name, env.Description)
	if err != nil {
		return fmt.Errorf("mysql/environment: upsert %q: %w", env.Name, err)
	}
	return nil
}

// Delete removes an environment by name.
func (r *EnvironmentRepository) Delete(name string) error {
	ctx := context.Background()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM environments WHERE name = ?`, name); err != nil {
		return fmt.Errorf("mysql/environment: delete %q: %w", name, err)
	}
	return nil
}

package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// maxStoredName is the longest credential, secret, environment or key field a data table keeps.
const maxStoredName = 255

var (
	// ErrDataTableInvalid is wrapped when a data table cannot be saved as it was given.
	ErrDataTableInvalid = errors.New("invalid data table")
	// ErrDataTableSetup is wrapped when a saved data table can no longer be used, for example because
	// its data model or credential is gone.
	ErrDataTableSetup = errors.New("this data table cannot be used as it is set up")
	// ErrDataTableDatabase is wrapped when the customer database fails or takes too long.
	ErrDataTableDatabase = errors.New("query the database")
)

type (
	// DataTableService manages the tables that may be queried, and queries them (ADR-0087).
	DataTableService interface {
		List() ([]*datamodel.DataTable, error)
		Get(name string) (*datamodel.DataTable, error)
		// Save inserts the table or replaces the one with its name.
		Save(table *datamodel.DataTable) error
		// Delete removes the table from the list. The table in the customer database stays.
		Delete(name string) error
		// Query reads one page of rows.
		Query(ctx context.Context, name string, q sqlpkg.FindQuery) (*sqlpkg.Page, error)
	}

	// DefaultDataTableService is the default DataTableService implementation.
	DefaultDataTableService struct {
		repo               repositories.DataTableRepository
		registry           *datamodel.Registry
		secrets            secrets.SecretStore
		defaultEnvironment string
	}
)

// NewDataTableService returns a new DataTableService.
func NewDataTableService(
	repo repositories.DataTableRepository, registry *datamodel.Registry, store secrets.SecretStore, cfg *config.Config,
) DataTableService {
	return &DefaultDataTableService{repo: repo, registry: registry, secrets: store, defaultEnvironment: cfg.Environment}
}

// List returns every data table, by name.
func (s *DefaultDataTableService) List() ([]*datamodel.DataTable, error) {
	return s.repo.List()
}

// Get returns a data table by name.
func (s *DefaultDataTableService) Get(name string) (*datamodel.DataTable, error) {
	return s.repo.Find(name)
}

// Save checks a data table against its model and saves it. The database is not asked for anything,
// so the table may be made later.
func (s *DefaultDataTableService) Save(table *datamodel.DataTable) error {
	ref, err := datamodel.ParseReference(table.Name)
	if err != nil || ref.Version != 0 {
		return fmt.Errorf("%w: the name has lower case letters, digits, \"-\", \"_\" and \".\"", ErrDataTableInvalid)
	}
	if table.Driver == "" {
		table.Driver = sqlpkg.DriverPostgres
	}
	connection := storedConnection{credential: table.Credential, secret: table.Secret}
	if err := connection.check(); err != nil {
		return fmt.Errorf("%w: %w", ErrDataTableInvalid, err)
	}
	for _, name := range append([]string{table.Driver, table.Credential, table.Secret, table.Environment}, table.Key...) {
		if len(name) > maxStoredName {
			return fmt.Errorf("%w: a name is longer than %d characters", ErrDataTableInvalid, maxStoredName)
		}
	}
	model, err := s.registry.Load(table.DataModel)
	if err != nil {
		if isModelMistake(err) {
			return fmt.Errorf("%w: dataModel: %w", ErrDataTableInvalid, err)
		}
		return err
	}
	if err := sqlpkg.CheckTable(table.Driver, table.Table, model, table.Key); err != nil {
		return fmt.Errorf("%w: %w", ErrDataTableInvalid, err)
	}
	return s.repo.Save(table)
}

func isModelMistake(err error) bool {
	return errors.Is(err, datamodel.ErrNotFound) || errors.Is(err, datamodel.ErrInvalidReference) || errors.Is(err, datamodel.ErrInvalidSchema)
}

// Delete removes a data table from the list.
func (s *DefaultDataTableService) Delete(name string) error {
	return s.repo.Delete(name)
}

// Query reads one page of rows of a data table.
func (s *DefaultDataTableService) Query(ctx context.Context, name string, q sqlpkg.FindQuery) (*sqlpkg.Page, error) {
	table, err := s.repo.Find(name)
	if err != nil {
		return nil, err
	}
	model, err := s.registry.Load(table.DataModel)
	if err != nil {
		if isModelMistake(err) {
			return nil, fmt.Errorf("%w: dataModel: %w", ErrDataTableSetup, err)
		}
		return nil, err
	}
	environment := table.Environment
	if environment == "" {
		environment = s.defaultEnvironment
	}
	dsn, err := storedDSN(ctx, s.secrets, storedConnection{credential: table.Credential, secret: table.Secret, environment: environment})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDataTableSetup, err)
	}
	page, err := sqlpkg.Find(ctx, sqlpkg.TableSource{Driver: table.Driver, DSN: dsn, Table: table.Table, Model: model, Key: table.Key}, q)
	switch {
	case err == nil:
		return page, nil
	case errors.Is(err, sqlpkg.ErrBadQuery), errors.Is(err, sqlpkg.ErrTooManyItems):
		return nil, err
	case errors.Is(err, sqlpkg.ErrTableSetup):
		return nil, fmt.Errorf("%w: %w", ErrDataTableSetup, err)
	}
	return nil, fmt.Errorf("%w: %w", ErrDataTableDatabase, err)
}

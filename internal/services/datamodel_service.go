package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// ErrDescribeSQL is wrapped by failures of the customer database, or of what was asked of it.
var ErrDescribeSQL = errors.New("read the columns from the database")

type (
	// DataModelService manages the saved data models (ADR-0060).
	DataModelService interface {
		// List returns the latest version of every model, without the schemas.
		List() ([]*datamodel.Model, error)
		// ListVersions returns the versions of a model, newest first and without the schemas.
		ListVersions(id string) ([]*datamodel.Model, error)
		// Get returns a model by reference: "customer" or "customer@2".
		Get(reference string) (*datamodel.Model, error)
		// Save checks a schema and saves it as the next version. A schema equal to the latest one
		// makes no version: created is false and the latest is returned.
		Save(id string, schema json.RawMessage) (model *datamodel.Model, created bool, err error)
		// Delete removes a model with all its versions.
		Delete(id string) error
		// FromSQL makes a model from the columns of a table or query. A dry run is not saved, and
		// its Version is 0.
		FromSQL(ctx context.Context, id string, req DataModelFromSQL) (model *datamodel.Model, created bool, err error)
	}

	// DataModelFromSQL says where to read the columns. The connection string never comes in the
	// request: Credential ("erp", or "erp.url" for a field other than dsn) or Secret names it.
	DataModelFromSQL struct {
		Driver      string
		Credential  string
		Secret      string
		Environment string
		Table       string
		SQL         string
		Args        []any
		DryRun      bool
	}

	// DefaultDataModelService is the default DataModelService implementation.
	DefaultDataModelService struct {
		repo     repositories.DataModelRepository
		registry *datamodel.Registry
		secrets  secrets.SecretStore
	}
)

// NewDataModelService returns a new DataModelService.
func NewDataModelService(
	repo repositories.DataModelRepository, registry *datamodel.Registry, store secrets.SecretStore,
) DataModelService {
	return &DefaultDataModelService{repo: repo, registry: registry, secrets: store}
}

// List returns the latest version of every model.
func (s *DefaultDataModelService) List() ([]*datamodel.Model, error) {
	return s.repo.List()
}

// ListVersions returns the versions of a model, newest first.
func (s *DefaultDataModelService) ListVersions(id string) ([]*datamodel.Model, error) {
	return s.repo.ListVersions(id)
}

// Get returns a model by reference.
func (s *DefaultDataModelService) Get(reference string) (*datamodel.Model, error) {
	ref, err := datamodel.ParseReference(reference)
	if err != nil {
		return nil, err
	}
	return s.repo.Find(ref.ID, ref.Version)
}

// Save checks a schema and saves it as the next version, unless it equals the latest one.
func (s *DefaultDataModelService) Save(id string, schema json.RawMessage) (*datamodel.Model, bool, error) {
	model, err := s.check(id, schema)
	if err != nil {
		return nil, false, err
	}
	return s.add(model)
}

func (s *DefaultDataModelService) check(id string, schema json.RawMessage) (*datamodel.Model, error) {
	model, err := datamodel.New(id, schema)
	if err != nil {
		return nil, err
	}
	_, err = s.registry.Compile(model)
	return model, err
}

func (s *DefaultDataModelService) add(model *datamodel.Model) (*datamodel.Model, bool, error) {
	latest, err := s.repo.Find(model.ID, 0)
	if err != nil && !errors.Is(err, datamodel.ErrNotFound) {
		return nil, false, err
	}
	if err == nil && datamodel.SameSchema(latest.Schema, model.Schema) {
		return latest, false, nil
	}
	if err := s.repo.Add(model); err != nil {
		return nil, false, err
	}
	return model, true, nil
}

// Delete removes a model with all its versions.
func (s *DefaultDataModelService) Delete(id string) error {
	return s.repo.Delete(id)
}

// FromSQL makes a model from the columns of a table or query.
func (s *DefaultDataModelService) FromSQL(ctx context.Context, id string, req DataModelFromSQL) (*datamodel.Model, bool, error) {
	if _, err := datamodel.New(id, json.RawMessage(`{}`)); err != nil {
		return nil, false, err
	}
	dsn, err := storedDSN(ctx, s.secrets, storedConnection{credential: req.Credential, secret: req.Secret, environment: req.Environment})
	if err != nil {
		return nil, false, err
	}
	described, err := sqlpkg.Describe(ctx, sqlpkg.DescribeRequest{
		Driver: req.Driver, DSN: dsn, Table: req.Table, SQL: req.SQL, Args: req.Args,
	})
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrDescribeSQL, err)
	}
	schema, err := json.Marshal(described)
	if err != nil {
		return nil, false, fmt.Errorf("encode schema: %w", err)
	}
	model, err := s.check(id, schema)
	if err != nil || req.DryRun {
		return model, false, err
	}
	return s.add(model)
}

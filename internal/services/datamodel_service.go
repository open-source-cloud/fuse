package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// defaultDSNField is the credential field that holds a connection string.
const defaultDSNField = "dsn"

var (
	// ErrDataModelConnection is returned when the request does not name one stored connection string.
	ErrDataModelConnection = errors.New("give either credential or secret, the stored connection string of the database")
	// ErrDescribeSQL is wrapped by failures of the customer database, or of what was asked of it.
	ErrDescribeSQL = errors.New("read the columns from the database")
)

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
	dsn, err := s.dsn(ctx, req)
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

func (s *DefaultDataModelService) dsn(ctx context.Context, req DataModelFromSQL) (string, error) {
	if (req.Credential == "") == (req.Secret == "") {
		return "", ErrDataModelConnection
	}
	name, shown := req.Secret, "secret "+req.Secret
	if req.Credential != "" {
		// Field names have no dot and credential ids may, so the field is after the last one. The
		// whole name is tried first, since erp.prod may be an id.
		shown = "credential " + req.Credential
		name = secrets.CredentialSecretName(req.Credential, defaultDSNField)
		if value, err := s.resolve(ctx, req.Environment, name); err == nil {
			return value, nil
		}
		dot := strings.LastIndex(req.Credential, ".")
		if dot < 0 {
			return "", fmt.Errorf("%w: %s has no %s field in this environment", ErrDataModelConnection, shown, defaultDSNField)
		}
		name = secrets.CredentialSecretName(req.Credential[:dot], req.Credential[dot+1:])
	}
	value, err := s.resolve(ctx, req.Environment, name)
	if err != nil {
		return "", fmt.Errorf("%w: %s not found in this environment", ErrDataModelConnection, shown)
	}
	return value, nil
}

func (s *DefaultDataModelService) resolve(ctx context.Context, environment, name string) (string, error) {
	value, err := s.secrets.Resolve(ctx, secrets.Scope{Environment: environment}, name)
	if err != nil {
		return "", err
	}
	return value.Reveal(), nil
}

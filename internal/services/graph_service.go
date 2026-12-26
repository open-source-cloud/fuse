// Package services provide the services for the application
package services

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/rs/zerolog/log"
)

type (
	// GraphService represents the transactional and logical service to manage workflow.Graph
	GraphService interface {
		FindByID(schemaID string) (*workflow.Graph, error)
		// FindByIDAndVersion retrieves the graph for a specific schema version.
		FindByIDAndVersion(schemaID string, version int) (*workflow.Graph, error)
		// ListSchemas returns lightweight metadata for every stored graph schema.
		ListSchemas() ([]repositories.GraphSchemaListItem, error)
		// ListVersions returns all recorded versions for a schema.
		ListVersions(schemaID string) ([]workflow.SchemaVersion, error)
		// GetVersionHistory returns aggregate version metadata for a schema.
		GetVersionHistory(schemaID string) (*workflow.SchemaVersionHistory, error)
		// Upsert creates or updates a schema, always creating a new version.
		Upsert(schemaID string, schema *workflow.GraphSchema) (*workflow.Graph, error)
		// UpsertWithComment is Upsert with a comment on the new version, such as the commit it comes from.
		UpsertWithComment(schemaID string, schema *workflow.GraphSchema, comment string) (*workflow.Graph, error)
		// ValidateSchema checks the JSON of a schema without saving it, and returns every problem.
		// schemaID, when set, replaces the id in the JSON, as Upsert does.
		ValidateSchema(schemaID string, schemaJSON []byte) ([]workflow.SchemaProblem, error)
		// SetActiveVersion activates a specific existing version of a schema.
		SetActiveVersion(schemaID string, version int) error
		// Rollback creates a new version with the content of an older version and activates it.
		Rollback(schemaID string, toVersion int, comment string) (*workflow.SchemaVersion, error)
		// EnsureNodeMetadata populates function metadata on graph nodes if not already present.
		// This is needed when a graph is loaded from persistence without package registry access.
		EnsureNodeMetadata(graph *workflow.Graph) error
	}
	// DefaultGraphService is the default implementation of the GraphService interface
	DefaultGraphService struct {
		graphRepo       repositories.GraphRepository
		packageRegistry packages.Registry
		contracts       ContractChecker
	}

	// ContractChecker refuses a schema whose input, output or webhook cannot be served.
	ContractChecker interface {
		CheckSchema(schema *workflow.GraphSchema) error
	}

	// GraphServiceOption configures a GraphService
	GraphServiceOption func(*DefaultGraphService)
)

// WithContracts checks the contracts of a schema when it is saved.
func WithContracts(contracts ContractChecker) GraphServiceOption {
	return func(gs *DefaultGraphService) { gs.contracts = contracts }
}

// NewGraphService returns a new GraphService
func NewGraphService(
	graphRepo repositories.GraphRepository,
	packageRegistry packages.Registry,
	options ...GraphServiceOption,
) GraphService {
	gs := &DefaultGraphService{
		graphRepo:       graphRepo,
		packageRegistry: packageRegistry,
	}
	for _, option := range options {
		option(gs)
	}
	return gs
}

// FindByID finds a workflow.GraphSchema by ID
func (gs *DefaultGraphService) FindByID(schemaID string) (*workflow.Graph, error) {
	graph, err := gs.graphRepo.FindByID(schemaID)
	if err != nil {
		return nil, err
	}

	// populate the metadata of the graph's nodes if the nodes are not set
	if !graph.IsNodesMetadataPopulated() {
		if err := gs.populateNodeMetadata(graph, nil); err != nil {
			return nil, err
		}
	}

	return graph, nil
}

// FindByIDAndVersion retrieves the graph for a specific schema version.
func (gs *DefaultGraphService) FindByIDAndVersion(schemaID string, version int) (*workflow.Graph, error) {
	graph, err := gs.graphRepo.FindByIDAndVersion(schemaID, version)
	if err != nil {
		return nil, err
	}

	if !graph.IsNodesMetadataPopulated() {
		if err := gs.populateNodeMetadata(graph, nil); err != nil {
			return nil, err
		}
	}

	return graph, nil
}

// ListSchemas lists all stored graph schemas from the repository.
func (gs *DefaultGraphService) ListSchemas() ([]repositories.GraphSchemaListItem, error) {
	return gs.graphRepo.List()
}

// ListVersions returns all recorded versions for a schema.
func (gs *DefaultGraphService) ListVersions(schemaID string) ([]workflow.SchemaVersion, error) {
	return gs.graphRepo.ListVersions(schemaID)
}

// GetVersionHistory returns aggregate version metadata for a schema.
func (gs *DefaultGraphService) GetVersionHistory(schemaID string) (*workflow.SchemaVersionHistory, error) {
	return gs.graphRepo.GetVersionHistory(schemaID)
}

// Upsert upserts a workflow.GraphSchema into the database, creating a new version on each call.
func (gs *DefaultGraphService) Upsert(schemaID string, schema *workflow.GraphSchema) (*workflow.Graph, error) {
	return gs.UpsertWithComment(schemaID, schema, "")
}

// UpsertWithComment is Upsert with a comment on the new version.
func (gs *DefaultGraphService) UpsertWithComment(schemaID string, schema *workflow.GraphSchema, comment string) (*workflow.Graph, error) {
	return gs.upsertGraph(schemaID, schema, comment)
}

// ValidateSchema checks the JSON of a schema without saving it.
func (gs *DefaultGraphService) ValidateSchema(schemaID string, schemaJSON []byte) ([]workflow.SchemaProblem, error) {
	lookups := workflow.SchemaLookups{SchemaExists: gs.schemaExists, Contracts: gs.checkContracts}
	if gs.packageRegistry != nil {
		lookups.Function = FunctionLookup(gs.packageRegistry)
	}
	return workflow.CheckSchema(schemaID, schemaJSON, lookups)
}

func (gs *DefaultGraphService) schemaExists(schemaID string) (bool, error) {
	_, err := gs.graphRepo.FindByID(schemaID)
	if errors.Is(err, repositories.ErrGraphNotFound) || errors.Is(err, objectstore.ErrObjectNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SetActiveVersion activates a specific existing version of a schema.
func (gs *DefaultGraphService) SetActiveVersion(schemaID string, version int) error {
	if err := gs.refuseDeleted(schemaID); err != nil {
		return err
	}
	graph, err := gs.graphRepo.FindByIDAndVersion(schemaID, version)
	if err != nil {
		if errors.Is(err, repositories.ErrSchemaVersionNotFound) {
			return repositories.ErrSchemaVersionNotFound
		}
		return err
	}
	// An old version can use a package that was deleted since.
	if err := gs.EnsureNodeMetadata(graph); err != nil {
		return err
	}
	return gs.graphRepo.SetActiveVersion(schemaID, version)
}

// refuseDeleted returns ErrGraphNotFound for a schema that does not exist or was deleted, whose
// versions can still be read. Another failure is left for the caller, who may be about to repair it.
func (gs *DefaultGraphService) refuseDeleted(schemaID string) error {
	if _, err := gs.graphRepo.FindByID(schemaID); errors.Is(err, repositories.ErrGraphNotFound) {
		return err
	}
	return nil
}

// Rollback creates a new version with the content of an older version and activates it.
func (gs *DefaultGraphService) Rollback(schemaID string, toVersion int, comment string) (*workflow.SchemaVersion, error) {
	if err := gs.refuseDeleted(schemaID); err != nil {
		return nil, err
	}
	oldGraph, err := gs.graphRepo.FindByIDAndVersion(schemaID, toVersion)
	if err != nil {
		if errors.Is(err, repositories.ErrSchemaVersionNotFound) {
			return nil, fmt.Errorf("version %d not found for schema %s: %w", toVersion, schemaID, repositories.ErrSchemaVersionNotFound)
		}
		return nil, err
	}

	history, err := gs.graphRepo.GetVersionHistory(schemaID)
	if err != nil {
		return nil, err
	}

	newVersionNum := history.LatestVersion + 1
	oldSchema := oldGraph.Schema()

	// Build and populate the graph so FindByID returns a metadata-populated graph
	newGraph, err := workflow.NewGraph(&oldSchema)
	if err != nil {
		return nil, fmt.Errorf("rollback: rebuild graph: %w", err)
	}
	if err := gs.populateNodeMetadata(newGraph, oldSchema.Nodes); err != nil {
		return nil, fmt.Errorf("rollback: populate node metadata: %w", err)
	}
	if err := gs.graphRepo.Save(newGraph); err != nil {
		return nil, fmt.Errorf("rollback: save graph: %w", err)
	}

	sv := &workflow.SchemaVersion{
		SchemaID:  schemaID,
		Version:   newVersionNum,
		Schema:    oldSchema,
		CreatedAt: time.Now().UTC(),
		Comment:   comment,
		IsActive:  true,
	}
	if err := gs.graphRepo.SaveVersion(sv); err != nil {
		return nil, fmt.Errorf("rollback: save version: %w", err)
	}

	return sv, nil
}

func (gs *DefaultGraphService) upsertGraph(schemaID string, schema *workflow.GraphSchema, comment string) (*workflow.Graph, error) {
	// the API key is canonical: must match trigger and GET /schemas/{id}.
	if schemaID != "" {
		schema.ID = schemaID
	}
	if schema.ID == "" {
		return nil, errors.New("graph schema id is required")
	}
	if err := schema.CheckStaticInputs(); err != nil {
		return nil, err
	}
	if err := schema.CheckUndo(); err != nil {
		return nil, err
	}
	if err := schema.CheckA2A(); err != nil {
		return nil, err
	}
	if err := gs.checkContracts(schema); err != nil {
		return nil, err
	}
	if err := schema.TriggerConfig.CheckScheduleInput(); err != nil {
		return nil, err
	}
	if err := schema.CheckChat(); err != nil {
		return nil, err
	}
	if err := schema.CheckPriority(); err != nil {
		return nil, err
	}
	if err := schema.CheckDebounce(); err != nil {
		return nil, err
	}
	if err := schema.CheckRunMetadata(); err != nil {
		return nil, err
	}

	graph, err := gs.graphRepo.FindByID(schema.ID)
	if err != nil {
		if errors.Is(err, repositories.ErrGraphNotFound) {
			return gs.createVersioned(schema, comment)
		}
		if !errors.Is(err, objectstore.ErrObjectNotFound) {
			return nil, err
		}
		// The schema is known but its definition is gone. Saving it again repairs it, as its next version.
		log.Warn().Err(err).Str("schema", schema.ID).Msg("saving over a schema whose definition is missing")
		if graph, err = workflow.NewGraph(schema); err != nil {
			return nil, err
		}
	}

	if graph == nil {
		return gs.createVersioned(schema, comment)
	}

	return gs.updateVersioned(graph, schema, comment)
}

// checkContracts needs the data models to check the JSON Schemas. A service made without them, as
// in a command that only reads a file, checks the rest.
func (gs *DefaultGraphService) checkContracts(schema *workflow.GraphSchema) error {
	if gs.contracts == nil {
		return schema.CheckContract()
	}
	return gs.contracts.CheckSchema(schema)
}

// createVersioned creates a new graph and records it as version 1, or as the next version of a schema
// that was deleted before.
func (gs *DefaultGraphService) createVersioned(schema *workflow.GraphSchema, comment string) (*workflow.Graph, error) {
	graph, err := workflow.NewGraph(schema)
	if err != nil {
		return nil, err
	}

	if err := gs.populateNodeMetadata(graph, schema.Nodes); err != nil {
		return nil, err
	}

	version, err := gs.nextVersion(schema.ID)
	if err != nil {
		return nil, err
	}
	if err := gs.graphRepo.Save(graph); err != nil {
		return nil, err
	}

	sv := &workflow.SchemaVersion{
		SchemaID:  schema.ID,
		Version:   version,
		Schema:    schema.Clone(),
		CreatedAt: time.Now().UTC(),
		Comment:   comment,
		IsActive:  true,
	}
	if err := gs.graphRepo.SaveVersion(sv); err != nil {
		return nil, err
	}

	return graph, nil
}

func (gs *DefaultGraphService) nextVersion(schemaID string) (int, error) {
	history, err := gs.graphRepo.GetVersionHistory(schemaID)
	if errors.Is(err, repositories.ErrGraphNotFound) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return history.LatestVersion + 1, nil
}

// updateVersioned updates an existing graph and records it as the next version.
func (gs *DefaultGraphService) updateVersioned(graph *workflow.Graph, schema *workflow.GraphSchema, comment string) (*workflow.Graph, error) {
	if err := schema.Validate(); err != nil {
		return nil, err
	}

	// Determine next version number before mutating the graph
	newVersionNum, err := gs.nextVersion(schema.ID)
	if err != nil {
		return nil, err
	}

	if err := graph.UpdateSchema(schema); err != nil {
		return nil, err
	}

	if err := gs.populateNodeMetadata(graph, schema.Nodes); err != nil {
		return nil, err
	}

	if err := gs.graphRepo.Save(graph); err != nil {
		return nil, err
	}

	sv := &workflow.SchemaVersion{
		SchemaID:  schema.ID,
		Version:   newVersionNum,
		Schema:    schema.Clone(),
		CreatedAt: time.Now().UTC(),
		Comment:   comment,
		IsActive:  true,
	}
	if err := gs.graphRepo.SaveVersion(sv); err != nil {
		return nil, err
	}

	return graph, nil
}

// EnsureNodeMetadata populates function metadata on graph nodes if not already present.
func (gs *DefaultGraphService) EnsureNodeMetadata(graph *workflow.Graph) error {
	if graph.IsNodesMetadataPopulated() {
		return nil
	}
	return gs.populateNodeMetadata(graph, nil)
}

// populateNodeMetadata populates the metadata of the graph's nodes
func (gs *DefaultGraphService) populateNodeMetadata(graph *workflow.Graph, nodes []*workflow.NodeSchema) error {
	log.Debug().Msgf("populating node metadata for graph %s with %d nodes", graph.ID(), len(nodes))

	// if the package registry is not set, return nil
	// in the mermaid flowchart; the nodes are not populated with the metadata
	if gs.packageRegistry == nil {
		log.Warn().Msg("package registry is not set, skipping node metadata population")
		return nil
	}

	// if the nodes are not set, use the schema's nodes to populate the metadata
	if len(nodes) == 0 {
		schema := graph.Schema()
		nodes = schema.Nodes
	}

	functionMetadata := FunctionLookup(gs.packageRegistry)
	for _, node := range nodes {
		pkgFnMetadata, err := functionMetadata(node.Function)
		if err != nil {
			log.Error().Err(err).Msgf("failed to get function %s metadata for node %s", node.Function, node.ID)
			return nodeFunctionError(node, err)
		}
		if err := graph.UpdateNodeMetadata(node.ID, pkgFnMetadata); err != nil {
			log.Error().Err(err).Msgf("failed to update node %s metadata", node.ID)
			return err
		}
		if err := populateUndoMetadata(graph, node, functionMetadata); err != nil {
			log.Error().Err(err).Msgf("failed to set the metadata of the undo of node %s", node.ID)
			return err
		}
	}

	return nil
}

func populateUndoMetadata(graph *workflow.Graph, node *workflow.NodeSchema, lookup func(string) (*packages.FunctionMetadata, error)) error {
	if node.Undo == nil {
		return nil
	}
	metadata, err := lookup(node.Undo.Function)
	if err != nil {
		return fmt.Errorf("undo of node %q: function %q: %w", node.ID, node.Undo.Function, err)
	}
	return graph.UpdateUndoMetadata(node.ID, metadata)
}

// FunctionLookup returns a function that finds the metadata of a registered function by its full
// id, "<package id>/<function>".
func FunctionLookup(registry packages.Registry) func(functionID string) (*packages.FunctionMetadata, error) {
	return func(functionID string) (*packages.FunctionMetadata, error) {
		slash := strings.LastIndex(functionID, "/")
		if slash <= 0 {
			return nil, workflow.ErrInvalidFunctionFormat
		}
		pkg, err := registry.Get(functionID[:slash])
		if err != nil {
			return nil, err
		}
		return pkg.GetFunctionMetadata(functionID)
	}
}

// nodeFunctionError names the node and function that could not be resolved.
func nodeFunctionError(node *workflow.NodeSchema, err error) error {
	return fmt.Errorf("node %q: function %q: %w", node.ID, node.Function, err)
}

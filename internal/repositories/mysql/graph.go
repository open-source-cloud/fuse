package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func graphObjectKey(id string) string {
	return fmt.Sprintf("schemas/%s/definition.json", id)
}

func graphVersionObjectKey(id string, version int) string {
	return fmt.Sprintf("schemas/%s/v%d/definition.json", id, version)
}

// GraphRepository implements repositories.GraphRepository backed by MySQL + ObjectStore.
type GraphRepository struct {
	repositories.GraphRepository
	db          *sql.DB
	store       objectstore.ObjectStore
	definitions *repositories.DefinitionCache
}

// NewGraphRepository creates a new MySQL-backed GraphRepository.
func NewGraphRepository(db *sql.DB, store objectstore.ObjectStore) repositories.GraphRepository {
	return &GraphRepository{db: db, store: store, definitions: repositories.NewDefinitionCache(store)}
}

// loadGraph loads a version of a schema, or the active one when version is 0.
func loadGraph(ctx context.Context, db queryer, definitions *repositories.DefinitionCache, schemaID string, version int) (*workflow.Graph, error) {
	query, args := `SELECT definition_ref, updated_at FROM graph_schemas WHERE schema_id = ?`, []any{schemaID}
	if version > 0 {
		query, args = `SELECT definition_ref, created_at FROM graph_schema_versions WHERE schema_id = ? AND version = ?`, []any{schemaID, version}
	}
	var defRef string
	var updatedAt time.Time
	if err := db.QueryRowContext(ctx, query, args...).Scan(&defRef, &updatedAt); err != nil {
		return nil, err
	}
	return buildGraph(ctx, definitions, defRef, updatedAt)
}

func buildGraph(ctx context.Context, definitions *repositories.DefinitionCache, defRef string, updatedAt time.Time) (*workflow.Graph, error) {
	data, err := definitions.Get(ctx, defRef, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("get object %q: %w", defRef, err)
	}
	schema, err := workflow.NewGraphSchemaFromJSON(data)
	if err != nil {
		return nil, fmt.Errorf("unmarshal schema: %w", err)
	}
	return newGraph(schema)
}

func newGraph(schema *workflow.GraphSchema) (*workflow.Graph, error) {
	graph, err := workflow.NewGraph(schema)
	if err != nil {
		return nil, fmt.Errorf("create graph: %w", err)
	}
	return graph, nil
}

func loadSchemaObject(ctx context.Context, store objectstore.ObjectStore, defRef string) (*workflow.GraphSchema, error) {
	data, err := store.Get(ctx, defRef)
	if err != nil {
		return nil, fmt.Errorf("get object %q: %w", defRef, err)
	}
	schema, err := workflow.NewGraphSchemaFromJSON(data)
	if err != nil {
		return nil, fmt.Errorf("unmarshal schema: %w", err)
	}
	return schema, nil
}

// FindByID retrieves a graph by its schema business ID.
func (r *GraphRepository) FindByID(id string) (*workflow.Graph, error) {
	ctx := context.Background()
	var (
		defRef     string
		updatedAt  time.Time
		disabledAt *time.Time
		reason     string
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT definition_ref, updated_at, disabled_at, disabled_reason
		FROM graph_schemas WHERE schema_id = ? AND deleted_at IS NULL
	`, id).Scan(&defRef, &updatedAt, &disabledAt, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, repositories.ErrGraphNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: find by id: %w", err)
	}
	graph, err := buildGraph(ctx, r.definitions, defRef, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: find by id: %w", err)
	}
	graph.SetDisabled(disabledState(disabledAt, reason))
	return graph, nil
}

// Disable turns a schema off.
func (r *GraphRepository) Disable(id string, disabled workflow.Disabled) error {
	if _, err := r.db.ExecContext(context.Background(), `
		UPDATE graph_schemas SET disabled_at = ?, disabled_reason = ?
		WHERE schema_id = ? AND disabled_at IS NULL AND deleted_at IS NULL
	`, disabled.At.UTC(), disabled.Reason, id); err != nil {
		return fmt.Errorf("mysql/graph: disable: %w", err)
	}
	return nil
}

// Enable turns a schema on.
func (r *GraphRepository) Enable(id string) error {
	if _, err := r.db.ExecContext(context.Background(),
		`UPDATE graph_schemas SET disabled_at = NULL, disabled_reason = '' WHERE schema_id = ?`, id); err != nil {
		return fmt.Errorf("mysql/graph: enable: %w", err)
	}
	return nil
}

// Delete marks a schema as deleted. Its row and versions stay for past executions.
func (r *GraphRepository) Delete(id string, at time.Time) error {
	if _, err := r.db.ExecContext(context.Background(), `
		UPDATE graph_schemas SET deleted_at = ?, disabled_at = NULL, disabled_reason = ''
		WHERE schema_id = ? AND deleted_at IS NULL
	`, at.UTC(), id); err != nil {
		return fmt.Errorf("mysql/graph: delete: %w", err)
	}
	return nil
}

func disabledState(at *time.Time, reason string) *workflow.Disabled {
	if at == nil {
		return nil
	}
	return &workflow.Disabled{At: at.UTC(), Reason: reason}
}

// List returns schema_id and name for all rows in graph_schemas, ordered by schema_id.
func (r *GraphRepository) List() ([]repositories.GraphSchemaListItem, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx, `
		SELECT schema_id, name, disabled_at, disabled_reason
		FROM graph_schemas WHERE deleted_at IS NULL ORDER BY schema_id
	`)
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]repositories.GraphSchemaListItem, 0)
	for rows.Next() {
		var id, name, reason string
		var disabledAt *time.Time
		if err := rows.Scan(&id, &name, &disabledAt, &reason); err != nil {
			return nil, fmt.Errorf("mysql/graph: list scan: %w", err)
		}
		out = append(out, repositories.GraphSchemaListItem{SchemaID: id, Name: name, Disabled: disabledState(disabledAt, reason)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/graph: list rows: %w", err)
	}
	return out, nil
}

// Save persists a graph's schema definition to the object store and metadata to MySQL.
func (r *GraphRepository) Save(graph *workflow.Graph) error {
	ctx := context.Background()
	schema := graph.Schema()

	data, err := json.Marshal(&schema)
	if err != nil {
		return fmt.Errorf("mysql/graph: marshal schema: %w", err)
	}

	objKey := graphObjectKey(schema.ID)
	if err := r.store.Put(ctx, objKey, data); err != nil {
		return fmt.Errorf("mysql/graph: put object: %w", err)
	}

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		var timeoutNs *int64
		if schema.Timeout != nil && schema.Timeout.Total.Duration() > 0 {
			ns := int64(schema.Timeout.Total.Duration() / time.Nanosecond)
			timeoutNs = &ns
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO graph_schemas (schema_id, name, timeout_total_ns, definition_ref, created_at, updated_at)
			VALUES (?, ?, ?, ?, NOW(6), NOW(6)) AS new
			ON DUPLICATE KEY UPDATE
				name = new.name,
				timeout_total_ns = new.timeout_total_ns,
				definition_ref = new.definition_ref,
				deleted_at = NULL,
				updated_at = NOW(6)
		`, schema.ID, schema.Name, timeoutNs, objKey)
		if err != nil {
			return fmt.Errorf("mysql/graph: upsert schema: %w", err)
		}

		if err := replaceKeyValues(ctx, tx, deleteSchemaTagsSQL, insertSchemaTagSQL, schema.ID, schema.Tags); err != nil {
			return fmt.Errorf("mysql/graph: tags: %w", err)
		}
		if err := replaceKeyValues(ctx, tx, deleteSchemaMetadataSQL, insertSchemaMetadataSQL, schema.ID, schema.Metadata); err != nil {
			return fmt.Errorf("mysql/graph: metadata: %w", err)
		}

		if _, err = tx.ExecContext(ctx, `DELETE FROM graph_schema_nodes WHERE schema_id = ?`, schema.ID); err != nil {
			return fmt.Errorf("mysql/graph: delete nodes: %w", err)
		}
		for _, node := range schema.Nodes {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO graph_schema_nodes (schema_id, node_id, function_ref) VALUES (?, ?, ?)`,
				schema.ID, node.ID, node.Function)
			if err != nil {
				return fmt.Errorf("mysql/graph: insert node: %w", err)
			}
		}

		return nil
	})
}

const (
	deleteSchemaTagsSQL     = "DELETE FROM graph_schema_tags WHERE schema_id = ?"
	insertSchemaTagSQL      = "INSERT INTO graph_schema_tags (schema_id, `key`, `value`) VALUES (?, ?, ?)"
	deleteSchemaMetadataSQL = "DELETE FROM graph_schema_metadata WHERE schema_id = ?"
	insertSchemaMetadataSQL = "INSERT INTO graph_schema_metadata (schema_id, `key`, `value`) VALUES (?, ?, ?)"
)

// replaceKeyValues rewrites the key/value rows of a schema in graph_schema_tags or graph_schema_metadata.
func replaceKeyValues(ctx context.Context, tx *sql.Tx, deleteSQL, insertSQL, schemaID string, values map[string]string) error {
	if _, err := tx.ExecContext(ctx, deleteSQL, schemaID); err != nil {
		return err
	}
	for k, v := range values {
		if _, err := tx.ExecContext(ctx, insertSQL, schemaID, k, v); err != nil {
			return err
		}
	}
	return nil
}

// FindByIDAndVersion retrieves the graph for a specific schema version.
func (r *GraphRepository) FindByIDAndVersion(id string, version int) (*workflow.Graph, error) {
	ctx := context.Background()

	var defRef string
	err := r.db.QueryRowContext(ctx,
		`SELECT definition_ref FROM graph_schema_versions WHERE schema_id = ? AND version = ?`, id, version,
	).Scan(&defRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, repositories.ErrSchemaVersionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: find by id and version: %w", err)
	}
	schema, err := loadSchemaObject(ctx, r.store, defRef)
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: find by id and version: %w", err)
	}
	return newGraph(schema)
}

// SaveVersion persists a new SchemaVersion. If sv.IsActive is true the active-version
// pointer on graph_schemas is updated.
func (r *GraphRepository) SaveVersion(sv *workflow.SchemaVersion) error {
	ctx := context.Background()

	data, err := json.Marshal(&sv.Schema)
	if err != nil {
		return fmt.Errorf("mysql/graph: marshal version schema: %w", err)
	}

	objKey := graphVersionObjectKey(sv.SchemaID, sv.Version)
	if err := r.store.Put(ctx, objKey, data); err != nil {
		return fmt.Errorf("mysql/graph: put version object: %w", err)
	}

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		_, err = tx.ExecContext(ctx, `
			INSERT INTO graph_schema_versions (schema_id, version, definition_ref, created_by, comment, is_active, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE
				definition_ref = new.definition_ref,
				created_by     = new.created_by,
				comment        = new.comment,
				is_active      = new.is_active
		`, sv.SchemaID, sv.Version, objKey, sv.CreatedBy, sv.Comment, sv.IsActive, sv.CreatedAt.UTC())
		if err != nil {
			return fmt.Errorf("mysql/graph: insert version: %w", err)
		}

		if sv.IsActive {
			if _, err = tx.ExecContext(ctx,
				`UPDATE graph_schema_versions SET is_active = FALSE WHERE schema_id = ? AND version <> ?`,
				sv.SchemaID, sv.Version); err != nil {
				return fmt.Errorf("mysql/graph: deactivate old versions: %w", err)
			}
			if _, err = tx.ExecContext(ctx,
				`UPDATE graph_schemas SET active_version = ? WHERE schema_id = ?`,
				sv.Version, sv.SchemaID); err != nil {
				return fmt.Errorf("mysql/graph: update active version: %w", err)
			}
		}

		return nil
	})
}

// ListVersions returns all recorded versions for a schema ordered by version ascending.
func (r *GraphRepository) ListVersions(schemaID string) ([]workflow.SchemaVersion, error) {
	ctx := context.Background()

	var exists bool
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM graph_schemas WHERE schema_id = ?)`, schemaID,
	).Scan(&exists); err != nil {
		return nil, fmt.Errorf("mysql/graph: check schema exists: %w", err)
	}
	if !exists {
		return nil, repositories.ErrGraphNotFound
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT version, definition_ref, created_by, comment, is_active, created_at
		FROM graph_schema_versions
		WHERE schema_id = ?
		ORDER BY version ASC
	`, schemaID)
	if err != nil {
		return nil, fmt.Errorf("mysql/graph: list versions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []workflow.SchemaVersion{}
	for rows.Next() {
		var (
			sv        = workflow.SchemaVersion{SchemaID: schemaID}
			defRef    string
			createdBy *string
			comment   *string
		)
		if err := rows.Scan(&sv.Version, &defRef, &createdBy, &comment, &sv.IsActive, &sv.CreatedAt); err != nil {
			return nil, fmt.Errorf("mysql/graph: scan version row: %w", err)
		}
		schema, err := loadSchemaObject(ctx, r.store, defRef)
		if errors.Is(err, objectstore.ErrObjectNotFound) {
			log.Error().Err(err).Str("schema", schemaID).Msg("version left out of the list: its definition is missing")
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("mysql/graph: version %d: %w", sv.Version, err)
		}
		sv.Schema = *schema
		if createdBy != nil {
			sv.CreatedBy = *createdBy
		}
		if comment != nil {
			sv.Comment = *comment
		}
		out = append(out, sv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/graph: list versions rows: %w", err)
	}
	return out, nil
}

// SetActiveVersion updates the active version pointer and definition_ref on graph_schemas
// so FindByID returns the correct schema.
func (r *GraphRepository) SetActiveVersion(schemaID string, version int) error {
	ctx := context.Background()

	var defRef string
	err := r.db.QueryRowContext(ctx,
		`SELECT definition_ref FROM graph_schema_versions WHERE schema_id = ? AND version = ?`,
		schemaID, version,
	).Scan(&defRef)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return repositories.ErrSchemaVersionNotFound
		}
		return fmt.Errorf("mysql/graph: set active version lookup: %w", err)
	}

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		if _, err = tx.ExecContext(ctx,
			`UPDATE graph_schema_versions SET is_active = (version = ?) WHERE schema_id = ?`,
			version, schemaID); err != nil {
			return fmt.Errorf("mysql/graph: update version is_active: %w", err)
		}
		if _, err = tx.ExecContext(ctx,
			`UPDATE graph_schemas SET active_version = ?, definition_ref = ?, updated_at = NOW(6) WHERE schema_id = ?`,
			version, defRef, schemaID); err != nil {
			return fmt.Errorf("mysql/graph: update active version on schema: %w", err)
		}

		return nil
	})
}

// GetVersionHistory returns aggregate version metadata for a schema.
func (r *GraphRepository) GetVersionHistory(schemaID string) (*workflow.SchemaVersionHistory, error) {
	ctx := context.Background()

	h := &workflow.SchemaVersionHistory{SchemaID: schemaID}
	err := r.db.QueryRowContext(ctx, `
		SELECT gs.active_version, COUNT(gsv.version), COALESCE(MAX(gsv.version), 0)
		FROM graph_schemas gs
		LEFT JOIN graph_schema_versions gsv ON gsv.schema_id = gs.schema_id
		WHERE gs.schema_id = ?
		GROUP BY gs.active_version
	`, schemaID).Scan(&h.ActiveVersion, &h.TotalVersions, &h.LatestVersion)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrGraphNotFound
		}
		return nil, fmt.Errorf("mysql/graph: get version history: %w", err)
	}
	return h, nil
}

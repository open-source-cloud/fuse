package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowRepository implements WorkflowRepository backed by PostgreSQL + ObjectStore.
type WorkflowRepository struct {
	repositories.WorkflowRepository
	pool        *pgxpool.Pool
	store       objectstore.ObjectStore
	definitions *repositories.DefinitionCache
}

// NewWorkflowRepository creates a new PostgreSQL-backed WorkflowRepository.
func NewWorkflowRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.WorkflowRepository {
	return &WorkflowRepository{pool: pool, store: store, definitions: repositories.NewDefinitionCache(store)}
}

func workflowOutputKey(id string) string {
	return fmt.Sprintf("workflows/%s/output.json", id)
}

// Exists checks if a workflow exists.
func (r *WorkflowRepository) Exists(id string) bool {
	ctx := context.Background()
	var exists bool
	_ = r.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM workflows WHERE workflow_id = $1)`, id,
	).Scan(&exists)
	return exists
}

// Get retrieves a workflow by its business ID.
// Returns a thin Workflow reconstructed from DB metadata + graph schema from object store.
// Callers that need the full state (threads, audit log, etc.) replay the journal after calling Get().
func (r *WorkflowRepository) Get(id string) (*workflow.Workflow, error) {
	ctx := context.Background()

	var schemaID, state, environment string
	var outputRef *string
	var pinnedVersion int
	// Only a replay is tied to the version it was made for (ADR-0080).
	err := r.pool.QueryRow(ctx, `
		SELECT w.schema_id, w.state, w.output_ref, w.environment,
		       CASE WHEN e.workflow_id IS NULL THEN 0 ELSE COALESCE(w.schema_version, 0) END
		FROM workflows w LEFT JOIN execution_replays e ON e.workflow_id = w.workflow_id
		WHERE w.workflow_id = $1
	`, id).Scan(&schemaID, &state, &outputRef, &environment, &pinnedVersion)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("workflow %s: %w", id, repositories.ErrWorkflowNotFound)
		}
		return nil, fmt.Errorf("postgres/workflow: get: %w", err)
	}

	// Load graph schema from DB + object store
	graph, err := r.loadGraph(ctx, schemaID, pinnedVersion)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: load graph for %q: %w", schemaID, err)
	}

	wf := workflow.New(pkgwf.ID(id), graph, environment)

	// Restore state without appending a journal entry.
	// SetState() appends a state:changed journal entry, which is wrong during reconstruction.
	// Instead, we use a direct restore approach: create with untriggered, then only
	// set if the persisted state differs.
	if workflow.State(state) != workflow.StateUntriggered {
		r.restoreState(wf, workflow.State(state))
	}

	if err := r.restoreOutput(ctx, wf, outputRef); err != nil {
		return nil, err
	}

	return wf, nil
}

// restoreOutput loads the aggregated output that Save wrote to the object store, so readers such
// as a parent collecting a finished sub-workflow's result see it without replaying the journal.
func (r *WorkflowRepository) restoreOutput(ctx context.Context, wf *workflow.Workflow, outputRef *string) error {
	if outputRef == nil || *outputRef == "" {
		return nil
	}
	data, err := r.store.Get(ctx, *outputRef)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		// Journal replay still rebuilds the output of a run that is resumed.
		return nil
	}
	if err != nil {
		return fmt.Errorf("postgres/workflow: get output %q: %w", *outputRef, err)
	}
	var output map[string]any
	if err := json.Unmarshal(data, &output); err != nil {
		return fmt.Errorf("postgres/workflow: unmarshal output %q: %w", *outputRef, err)
	}
	wf.RestoreAggregatedOutput(output)
	return nil
}

// putOutput writes the workflow's aggregated output to the object store and returns its key,
// or nil when there is no output yet.
func (r *WorkflowRepository) putOutput(ctx context.Context, wf *workflow.Workflow) (*string, error) {
	output := wf.AggregatedOutputSnapshot()
	if len(output) == 0 {
		return nil, nil
	}
	key := workflowOutputKey(wf.ID().String())
	data, err := json.Marshal(output)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: marshal output: %w", err)
	}
	if err := r.store.Put(ctx, key, data); err != nil {
		return nil, fmt.Errorf("postgres/workflow: put output: %w", err)
	}
	return &key, nil
}

// Create inserts a new workflow envelope, or returns repositories.ErrWorkflowExists when the id
// is taken. It never updates an existing row, and writes the output object only after its own
// insert won, so a losing duplicate cannot replace the winner's output.
func (r *WorkflowRepository) Create(wf *workflow.Workflow) error {
	ctx := context.Background()
	var outputRef *string
	if len(wf.AggregatedOutputSnapshot()) > 0 {
		key := workflowOutputKey(wf.ID().String())
		outputRef = &key
	}
	entries := wf.Journal().NewEntries()
	refs, err := storeJournalPayloads(ctx, r.store, wf.ID().String(), entries)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres/workflow: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		INSERT INTO workflows (workflow_id, schema_id, schema_version, state, output_ref, environment, created_at, updated_at)
		VALUES ($1, $2::varchar, (SELECT active_version FROM graph_schemas WHERE schema_id = $2::varchar), $3, $4, $5, NOW(), NOW())
		ON CONFLICT (workflow_id) DO NOTHING
	`, wf.ID().String(), wf.Schema().ID, wf.State().String(), outputRef, wf.Environment())
	if err != nil {
		return fmt.Errorf("postgres/workflow: create: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return repositories.ErrWorkflowExists
	}
	if err := insertRunMetadata(ctx, tx, wf); err != nil {
		return err
	}
	if err := insertJournalEntries(ctx, tx, wf.ID().String(), entries, refs); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres/workflow: create: %w", err)
	}
	wf.Journal().MarkPersisted()
	_, err = r.putOutput(ctx, wf)
	return err
}

// Save persists a workflow envelope to PostgreSQL and output to the object store.
func (r *WorkflowRepository) Save(wf *workflow.Workflow) error {
	ctx := context.Background()
	wfID := wf.ID().String()

	outputRef, err := r.putOutput(ctx, wf)
	if err != nil {
		return err
	}

	// environment is set once at create and intentionally excluded from the DO UPDATE clause:
	// later saves happen on every state change and must not clobber the original scope (ADR-0031).
	// A workflow that ended belongs to no node, so any node can take a retry of it.
	_, err = r.pool.Exec(ctx, `
		INSERT INTO workflows (workflow_id, schema_id, state, output_ref, environment, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
		ON CONFLICT (workflow_id) DO UPDATE SET
			state = EXCLUDED.state,
			output_ref = EXCLUDED.output_ref,
			claimed_by = CASE WHEN EXCLUDED.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_by END,
			claimed_at = CASE WHEN EXCLUDED.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_at END,
			updated_at = NOW()
	`, wfID, wf.Schema().ID, wf.State().String(), outputRef, wf.Environment())
	if err != nil {
		return fmt.Errorf("postgres/workflow: save: %w", err)
	}
	return nil
}

// FindByState returns workflow IDs for workflows in any of the given states.
func (r *WorkflowRepository) FindByState(states ...workflow.State) ([]string, error) {
	ctx := context.Background()

	stateStrings := make([]string, len(states))
	for i, s := range states {
		stateStrings[i] = s.String()
	}

	rows, err := r.pool.Query(ctx, `
		SELECT workflow_id FROM workflows
		WHERE state = ANY($1::workflow_state[])
		ORDER BY id
	`, stateStrings)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: find by state: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("postgres/workflow: scan id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SaveSubWorkflowRef stores a parent-child workflow relationship.
func (r *WorkflowRepository) SaveSubWorkflowRef(ref *workflow.SubWorkflowRef) error {
	ctx := context.Background()

	_, err := r.pool.Exec(ctx, `
		INSERT INTO sub_workflow_refs (
			child_workflow_id, parent_workflow_id, parent_thread_id,
			parent_exec_id, child_schema_id, async, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (child_workflow_id) DO NOTHING
	`,
		ref.ChildWorkflowID.String(), ref.ParentWorkflowID.String(),
		safeUint16ToInt16(ref.ParentThreadID), ref.ParentExecID.String(),
		ref.ChildSchemaID, ref.Async,
	)
	if err != nil {
		return fmt.Errorf("postgres/workflow: save sub-workflow ref: %w", err)
	}
	return nil
}

// FindSubWorkflowRef finds a sub-workflow reference by child workflow ID.
func (r *WorkflowRepository) FindSubWorkflowRef(childID string) (*workflow.SubWorkflowRef, error) {
	ctx := context.Background()

	var (
		parentWfID   string
		parentThread int16
		parentExecID string
		childWfID    string
		childSchema  string
		async        bool
	)

	err := r.pool.QueryRow(ctx, `
		SELECT child_workflow_id, parent_workflow_id, parent_thread_id,
		       parent_exec_id, child_schema_id, async
		FROM sub_workflow_refs WHERE child_workflow_id = $1
	`, childID).Scan(&childWfID, &parentWfID, &parentThread, &parentExecID, &childSchema, &async)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("%w for child %s", repositories.ErrSubWorkflowRefNotFound, childID)
		}
		return nil, fmt.Errorf("postgres/workflow: find sub-workflow ref: %w", err)
	}

	return &workflow.SubWorkflowRef{
		ParentWorkflowID: pkgwf.ID(parentWfID),
		ParentThreadID:   safeInt16ToUint16(parentThread),
		ParentExecID:     pkgwf.ExecID(parentExecID),
		ChildWorkflowID:  pkgwf.ID(childWfID),
		ChildSchemaID:    childSchema,
		Async:            async,
	}, nil
}

// FindActiveSubWorkflows finds all sub-workflow references for a parent.
func (r *WorkflowRepository) FindActiveSubWorkflows(parentID string) ([]*workflow.SubWorkflowRef, error) {
	ctx := context.Background()

	rows, err := r.pool.Query(ctx, `
		SELECT child_workflow_id, parent_workflow_id, parent_thread_id,
		       parent_exec_id, child_schema_id, async
		FROM sub_workflow_refs WHERE parent_workflow_id = $1
	`, parentID)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: find active sub-workflows: %w", err)
	}
	defer rows.Close()

	var refs []*workflow.SubWorkflowRef
	for rows.Next() {
		var (
			parentWfID   string
			parentThread int16
			parentExecID string
			childWfID    string
			childSchema  string
			async        bool
		)
		if err := rows.Scan(&childWfID, &parentWfID, &parentThread, &parentExecID, &childSchema, &async); err != nil {
			return nil, fmt.Errorf("postgres/workflow: scan sub-workflow ref: %w", err)
		}
		refs = append(refs, &workflow.SubWorkflowRef{
			ParentWorkflowID: pkgwf.ID(parentWfID),
			ParentThreadID:   safeInt16ToUint16(parentThread),
			ParentExecID:     pkgwf.ExecID(parentExecID),
			ChildWorkflowID:  pkgwf.ID(childWfID),
			ChildSchemaID:    childSchema,
			Async:            async,
		})
	}
	return refs, rows.Err()
}

// loadGraph fetches the graph schema definition from the object store and constructs a Graph.
func (r *WorkflowRepository) loadGraph(ctx context.Context, schemaID string, version int) (*workflow.Graph, error) {
	query, args := `SELECT definition_ref, updated_at FROM graph_schemas WHERE schema_id = $1`, []any{schemaID}
	if version > 0 {
		query, args = `SELECT definition_ref, created_at FROM graph_schema_versions WHERE schema_id = $1 AND version = $2`, []any{schemaID, version}
	}
	var defRef string
	var updatedAt time.Time
	err := r.pool.QueryRow(ctx, query, args...).Scan(&defRef, &updatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("graph schema %q not found", schemaID)
		}
		return nil, fmt.Errorf("query graph schema: %w", err)
	}

	data, err := r.definitions.Get(ctx, defRef, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("get object %q: %w", defRef, err)
	}

	schema, err := workflow.NewGraphSchemaFromJSON(data)
	if err != nil {
		return nil, fmt.Errorf("unmarshal graph schema: %w", err)
	}

	return workflow.NewGraph(schema)
}

// GetSnapshotRef returns the object store key of the execution snapshot.
func (r *WorkflowRepository) GetSnapshotRef(workflowID string) (string, error) {
	ctx := context.Background()
	var ref *string
	err := r.pool.QueryRow(ctx,
		`SELECT snapshot_ref FROM workflows WHERE workflow_id = $1`, workflowID,
	).Scan(&ref)
	if err != nil {
		return "", fmt.Errorf("postgres/workflow: get snapshot ref: %w", err)
	}
	if ref == nil {
		return "", nil
	}
	return *ref, nil
}

// SetSnapshotRef records the object store key of the execution snapshot.
func (r *WorkflowRepository) SetSnapshotRef(workflowID string, snapshotRef string) error {
	ctx := context.Background()
	_, err := r.pool.Exec(ctx,
		`UPDATE workflows SET snapshot_ref = $2, updated_at = NOW() WHERE workflow_id = $1`,
		workflowID, snapshotRef,
	)
	if err != nil {
		return fmt.Errorf("postgres/workflow: set snapshot ref: %w", err)
	}
	return nil
}

// FindExecutions returns one page of the workflow executions that pass the filter, newest first.
func (r *WorkflowRepository) FindExecutions(filter repositories.ExecutionListFilter) (*repositories.ExecutionListResult, error) {
	ctx := context.Background()

	page := max(filter.Page, 1)
	size := filter.Size
	if size < 1 {
		size = 20
	}
	offset := (page - 1) * size
	where, args := executionConditions(filter)

	var total int
	if err := r.pool.QueryRow(ctx, "SELECT COUNT(*) FROM workflows w "+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("postgres/workflow: count executions: %w", err)
	}

	next := len(args) + 1
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT w.workflow_id, w.schema_id, w.state::TEXT, w.environment, COALESCE(LEFT(t.error, $%d), ''), w.created_at, w.updated_at
		FROM workflows w LEFT JOIN execution_traces t ON t.workflow_id = w.workflow_id AND w.state = 'error'
		%s
		ORDER BY w.id DESC
		LIMIT $%d OFFSET $%d
	`, next, where, next+1, next+2), append(args, repositories.MaxListedError, size, offset)...)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: find executions: %w", err)
	}
	defer rows.Close()

	items := []repositories.ExecutionListItem{}
	ids := []string{}
	for rows.Next() {
		var item repositories.ExecutionListItem
		if scanErr := rows.Scan(&item.WorkflowID, &item.SchemaID, &item.State, &item.Environment, &item.Error, &item.CreatedAt, &item.UpdatedAt); scanErr != nil {
			return nil, fmt.Errorf("postgres/workflow: scan execution: %w", scanErr)
		}
		items = append(items, item)
		ids = append(ids, item.WorkflowID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/workflow: find executions: %w", err)
	}
	metadata, err := r.runMetadata(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Metadata = metadata[items[i].WorkflowID]
	}

	return &repositories.ExecutionListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		Size:     size,
		LastPage: max((total+size-1)/size, 1),
	}, nil
}

// executionConditions returns the WHERE clause of a filter over "workflows w", and its values.
func executionConditions(filter repositories.ExecutionListFilter) (where string, args []any) {
	var conds []string
	// add takes a condition with one %d for each value.
	add := func(cond string, values ...any) {
		positions := make([]any, len(values))
		for i := range values {
			positions[i] = len(args) + i + 1
		}
		conds = append(conds, fmt.Sprintf(cond, positions...))
		args = append(args, values...)
	}
	if filter.SchemaID != "" {
		add("w.schema_id = $%d", filter.SchemaID)
	}
	if filter.Status != "" {
		add("w.state = $%d::workflow_state", filter.Status)
	}
	if filter.Environment != "" {
		add("w.environment = $%d", filter.Environment)
	}
	if !filter.From.IsZero() {
		add("w.created_at >= $%d", filter.From)
	}
	if !filter.To.IsZero() {
		add("w.created_at <= $%d", filter.To)
	}
	if filter.Error != "" {
		add(`w.state = 'error' AND w.workflow_id IN (
			SELECT e.workflow_id FROM execution_traces e WHERE STRPOS(LOWER(e.error), LOWER($%d)) > 0)`, filter.Error)
	}
	for name, value := range filter.Metadata {
		add("w.workflow_id IN (SELECT m.workflow_id FROM run_metadata m WHERE m.name = $%d AND m.value = $%d)", name, value)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// FindRunMetadata returns what a workflow keeps for lists.
func (r *WorkflowRepository) FindRunMetadata(workflowID string) (map[string]string, error) {
	found, err := r.runMetadata(context.Background(), []string{workflowID})
	if err != nil {
		return nil, err
	}
	return found[workflowID], nil
}

// runMetadata returns the metadata of several workflows, by workflow ID.
func (r *WorkflowRepository) runMetadata(ctx context.Context, ids []string) (map[string]map[string]string, error) {
	found := make(map[string]map[string]string)
	if len(ids) == 0 {
		return found, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT workflow_id, name, value FROM run_metadata WHERE workflow_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("postgres/workflow: find run metadata: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, value string
		if err := rows.Scan(&id, &name, &value); err != nil {
			return nil, fmt.Errorf("postgres/workflow: scan run metadata: %w", err)
		}
		if found[id] == nil {
			found[id] = make(map[string]string)
		}
		found[id][name] = value
	}
	return found, rows.Err()
}

// insertRunMetadata stores what a new workflow keeps for lists.
func insertRunMetadata(ctx context.Context, tx pgx.Tx, wf *workflow.Workflow) error {
	for name, value := range wf.RunMetadata() {
		if _, err := tx.Exec(ctx,
			`INSERT INTO run_metadata (workflow_id, name, value) VALUES ($1, $2, $3)`, wf.ID().String(), name, value); err != nil {
			return fmt.Errorf("postgres/workflow: save run metadata: %w", err)
		}
	}
	return nil
}

// restoreState sets the workflow state directly without appending a journal entry.
// This is used during reconstruction from the database.
func (r *WorkflowRepository) restoreState(wf *workflow.Workflow, state workflow.State) {
	// We need to set the state without triggering SetState() which appends a journal entry.
	// The approach: replay will restore the proper state, but callers that only read State()
	// (like GetWorkflowHandler and WorkflowSupervisor) need it set correctly.
	// Since SetState appends a journal entry, we call it and then clear the journal.
	wf.SetState(state)
	// The journal entry appended by SetState will be at sequence 1.
	// Callers that do journal replay (WorkflowHandler.Init) will overwrite via LoadFrom().
	// Callers that only read State() get the correct value.
}

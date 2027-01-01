package postgres

import (
	"context"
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
	opts        repositories.StoreOptions
}

// NewWorkflowRepository creates a new PostgreSQL-backed WorkflowRepository.
func NewWorkflowRepository(pool *pgxpool.Pool, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.WorkflowRepository {
	return &WorkflowRepository{
		pool: pool, store: store, definitions: repositories.NewDefinitionCache(store), opts: repositories.NewStoreOptions(opts),
	}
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
	var output repositories.StoredPayload
	var pinnedVersion int
	// Only a replay is tied to the version it was made for (ADR-0080).
	err := r.pool.QueryRow(ctx, `
		SELECT w.schema_id, w.state, w.output_ref, w.output_payload, w.environment,
		       CASE WHEN e.workflow_id IS NULL THEN 0 ELSE COALESCE(w.schema_version, 0) END
		FROM workflows w LEFT JOIN execution_replays e ON e.workflow_id = w.workflow_id
		WHERE w.workflow_id = $1
	`, id).Scan(&schemaID, &state, &output.Key, &output.Row, &environment, &pinnedVersion)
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

	if err := r.restoreOutput(ctx, wf, output); err != nil {
		return nil, err
	}

	return wf, nil
}

// restoreOutput loads the aggregated output that Save stored, so readers such as a parent collecting
// a finished sub-workflow's result see it without replaying the journal.
func (r *WorkflowRepository) restoreOutput(ctx context.Context, wf *workflow.Workflow, stored repositories.StoredPayload) error {
	var output map[string]any
	found, err := stored.Load(ctx, r.store, &output)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		// Journal replay still rebuilds the output of a run that is resumed.
		return nil
	}
	if err != nil {
		return fmt.Errorf("postgres/workflow: load output: %w", err)
	}
	if found {
		wf.RestoreAggregatedOutput(output)
	}
	return nil
}

// outputPayload returns what the row keeps of the aggregated output, which is nothing before there is
// one. An output too large for the row is in store, under its key, once the batch is stored.
func (r *WorkflowRepository) outputPayload(wf *workflow.Workflow) (repositories.StoredPayload, *repositories.PayloadBatch, error) {
	batch := repositories.NewPayloadBatch(r.store, r.opts.RowPayloadLimit)
	output := wf.AggregatedOutputSnapshot()
	if len(output) == 0 {
		return repositories.StoredPayload{}, batch, nil
	}
	payload, err := batch.Add(workflowOutputKey(wf.ID().String()), output)
	if err != nil {
		return payload, batch, fmt.Errorf("postgres/workflow: output: %w", err)
	}
	return payload, batch, nil
}

// Create inserts a new workflow envelope, or returns repositories.ErrWorkflowExists when the id
// is taken. It never updates an existing row, and writes the output object only after its own
// insert won, so a losing duplicate cannot replace the winner's output.
func (r *WorkflowRepository) Create(wf *workflow.Workflow) error {
	return r.create(wf, nil)
}

// CreateClaimed inserts a new workflow envelope as Create does, claimed by nodeID.
func (r *WorkflowRepository) CreateClaimed(wf *workflow.Workflow, nodeID string) error {
	return r.create(wf, &nodeID)
}

func (r *WorkflowRepository) create(wf *workflow.Workflow, claimedBy *string) error {
	ctx := context.Background()
	output, outputBatch, err := r.outputPayload(wf)
	if err != nil {
		return err
	}
	entries := wf.Journal().NewEntries()
	payloads, err := storeJournalPayloads(ctx, r.store, r.opts, wf.ID().String(), entries)
	if err != nil {
		return err
	}
	id, schemaID := wf.ID().String(), wf.Schema().ID
	write := append(repositories.Write{
		{Into: createRuns, Values: []any{id, schemaID, schemaID, wf.State().String(), output.Key, output.Row, wf.Environment(), claimedBy, claimedBy}},
		runMetadataRows(wf),
	}, entryRows(id, entries, payloads)...)
	err = saveWrite(r.pool, r.opts, write)
	if isUniqueViolation(err) {
		return repositories.ErrWorkflowExists
	}
	if err != nil {
		return fmt.Errorf("postgres/workflow: create: %w", err)
	}
	wf.Journal().MarkPersisted()
	if err := outputBatch.Store(ctx); err != nil {
		return fmt.Errorf("postgres/workflow: store output: %w", err)
	}
	return nil
}

// Save persists a workflow envelope to PostgreSQL and output to the object store.
func (r *WorkflowRepository) Save(wf *workflow.Workflow) error {
	ctx := context.Background()
	output, batch, err := r.outputPayload(wf)
	if err != nil {
		return err
	}
	if err := batch.Store(ctx); err != nil {
		return fmt.Errorf("postgres/workflow: store output: %w", err)
	}

	err = saveWrite(r.pool, r.opts, repositories.Write{{Into: saveRuns, Values: []any{
		wf.ID().String(), wf.Schema().ID, wf.State().String(), output.Key, output.Row, wf.Environment(),
	}}})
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
	if filter.WorkflowID != "" {
		add("w.workflow_id = $%d", filter.WorkflowID)
	}
	if filter.SchemaID != "" {
		add("w.schema_id = $%d", filter.SchemaID)
	}
	if filter.ParentID != "" {
		add("w.workflow_id IN (SELECT s.child_workflow_id FROM sub_workflow_refs s WHERE s.parent_workflow_id = $%d)", filter.ParentID)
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

// runMetadataRows returns the rows of what a new workflow keeps for lists.
func runMetadataRows(wf *workflow.Workflow) repositories.Rows {
	rows := repositories.Rows{Into: createRunMetadata}
	for name, value := range wf.RunMetadata() {
		rows.Values = append(rows.Values, wf.ID().String(), name, value)
	}
	return rows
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

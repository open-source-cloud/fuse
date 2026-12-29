package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowRepository implements WorkflowRepository backed by MySQL + ObjectStore.
type WorkflowRepository struct {
	repositories.WorkflowRepository
	db          *sql.DB
	store       objectstore.ObjectStore
	definitions *repositories.DefinitionCache
	opts        repositories.StoreOptions
}

// NewWorkflowRepository creates a new MySQL-backed WorkflowRepository.
func NewWorkflowRepository(db *sql.DB, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.WorkflowRepository {
	return &WorkflowRepository{
		db: db, store: store, definitions: repositories.NewDefinitionCache(store), opts: repositories.NewStoreOptions(opts),
	}
}

func workflowOutputKey(id string) string {
	return fmt.Sprintf("workflows/%s/output.json", id)
}

// Exists checks if a workflow exists.
func (r *WorkflowRepository) Exists(id string) bool {
	ctx := context.Background()
	var exists bool
	_ = r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM workflows WHERE workflow_id = ?)`, id,
	).Scan(&exists)
	return exists
}

// Get retrieves a workflow by its business ID.
// Returns a thin Workflow reconstructed from DB metadata + graph schema from object store.
// Callers that need the full state replay the journal after calling Get().
func (r *WorkflowRepository) Get(id string) (*workflow.Workflow, error) {
	ctx := context.Background()

	var schemaID, state, environment string
	var output repositories.StoredPayload
	var pinnedVersion int
	// Only a replay is tied to the version it was made for (ADR-0080).
	err := r.db.QueryRowContext(ctx, `
		SELECT w.schema_id, w.state, w.output_ref, w.output_payload, w.environment,
		       CASE WHEN e.workflow_id IS NULL THEN 0 ELSE COALESCE(w.schema_version, 0) END
		FROM workflows w LEFT JOIN execution_replays e ON e.workflow_id = w.workflow_id
		WHERE w.workflow_id = ?
	`, id).Scan(&schemaID, &state, &output.Key, &output.Row, &environment, &pinnedVersion)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("workflow %s: %w", id, repositories.ErrWorkflowNotFound)
		}
		return nil, fmt.Errorf("mysql/workflow: get: %w", err)
	}

	graph, err := loadGraph(ctx, r.db, r.definitions, schemaID, pinnedVersion)
	if err != nil {
		return nil, fmt.Errorf("mysql/workflow: load graph for %q: %w", schemaID, err)
	}

	wf := workflow.New(pkgwf.ID(id), graph, environment)

	// SetState appends a state:changed journal entry; callers that replay the journal
	// overwrite it via LoadFrom, and callers that only read State() get the right value.
	if workflow.State(state) != workflow.StateUntriggered {
		wf.SetState(workflow.State(state))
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
		return fmt.Errorf("mysql/workflow: load output: %w", err)
	}
	if found {
		wf.RestoreAggregatedOutput(output)
	}
	return nil
}

// Save persists a workflow envelope to MySQL and output to the object store.
func (r *WorkflowRepository) Save(wf *workflow.Workflow) error {
	ctx := context.Background()
	output, batch, err := r.outputPayload(wf)
	if err != nil {
		return err
	}
	if err := batch.Store(ctx); err != nil {
		return fmt.Errorf("mysql/workflow: store output: %w", err)
	}

	err = saveWrite(r.db, r.opts, repositories.Write{{Into: saveRuns, Values: []any{
		wf.ID().String(), wf.Schema().ID, wf.State().String(), output.Key, output.Row, wf.Environment(),
	}}})
	if err != nil {
		return fmt.Errorf("mysql/workflow: save: %w", err)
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
		return payload, batch, fmt.Errorf("mysql/workflow: output: %w", err)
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
	err = saveWrite(r.db, r.opts, write)
	if isDuplicateEntry(err) {
		return repositories.ErrWorkflowExists
	}
	if err != nil {
		return fmt.Errorf("mysql/workflow: create: %w", err)
	}
	wf.Journal().MarkPersisted()
	if err := outputBatch.Store(ctx); err != nil {
		return fmt.Errorf("mysql/workflow: store output: %w", err)
	}
	return nil
}

// FindByState returns workflow IDs for workflows in any of the given states.
func (r *WorkflowRepository) FindByState(states ...workflow.State) ([]string, error) {
	if len(states) == 0 {
		return nil, nil
	}
	ctx := context.Background()

	args := make([]any, len(states))
	for i, s := range states {
		args[i] = s.String()
	}

	//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
	rows, err := r.db.QueryContext(ctx, `
		SELECT workflow_id FROM workflows
		WHERE state IN (`+inPlaceholders(len(args))+`)
		ORDER BY id
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/workflow: find by state: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("mysql/workflow: scan id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SaveSubWorkflowRef stores a parent-child workflow relationship. Saving the same child twice
// is a no-op.
func (r *WorkflowRepository) SaveSubWorkflowRef(ref *workflow.SubWorkflowRef) error {
	ctx := context.Background()

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO sub_workflow_refs (
			child_workflow_id, parent_workflow_id, parent_thread_id,
			parent_exec_id, child_schema_id, async, created_at
		) VALUES (?, ?, ?, ?, ?, ?, NOW(6))
		ON DUPLICATE KEY UPDATE child_workflow_id = child_workflow_id
	`,
		ref.ChildWorkflowID.String(), ref.ParentWorkflowID.String(),
		ref.ParentThreadID, ref.ParentExecID.String(),
		ref.ChildSchemaID, ref.Async,
	)
	if err != nil {
		return fmt.Errorf("mysql/workflow: save sub-workflow ref: %w", err)
	}
	return nil
}

const subWorkflowColumns = `child_workflow_id, parent_workflow_id, parent_thread_id,
	parent_exec_id, child_schema_id, async`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSubWorkflowRef(row rowScanner) (*workflow.SubWorkflowRef, error) {
	var (
		childWfID, parentWfID, parentExecID, childSchema string
		parentThread                                     uint16
		async                                            bool
	)
	if err := row.Scan(&childWfID, &parentWfID, &parentThread, &parentExecID, &childSchema, &async); err != nil {
		return nil, err
	}
	return &workflow.SubWorkflowRef{
		ParentWorkflowID: pkgwf.ID(parentWfID),
		ParentThreadID:   parentThread,
		ParentExecID:     pkgwf.ExecID(parentExecID),
		ChildWorkflowID:  pkgwf.ID(childWfID),
		ChildSchemaID:    childSchema,
		Async:            async,
	}, nil
}

// FindSubWorkflowRef finds a sub-workflow reference by child workflow ID.
func (r *WorkflowRepository) FindSubWorkflowRef(childID string) (*workflow.SubWorkflowRef, error) {
	ctx := context.Background()

	ref, err := scanSubWorkflowRef(r.db.QueryRowContext(ctx,
		`SELECT `+subWorkflowColumns+` FROM sub_workflow_refs WHERE child_workflow_id = ?`, childID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w for child %s", repositories.ErrSubWorkflowRefNotFound, childID)
		}
		return nil, fmt.Errorf("mysql/workflow: find sub-workflow ref: %w", err)
	}
	return ref, nil
}

// FindActiveSubWorkflows finds all sub-workflow references for a parent.
func (r *WorkflowRepository) FindActiveSubWorkflows(parentID string) ([]*workflow.SubWorkflowRef, error) {
	ctx := context.Background()

	rows, err := r.db.QueryContext(ctx,
		`SELECT `+subWorkflowColumns+` FROM sub_workflow_refs WHERE parent_workflow_id = ? ORDER BY id`, parentID)
	if err != nil {
		return nil, fmt.Errorf("mysql/workflow: find active sub-workflows: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var refs []*workflow.SubWorkflowRef
	for rows.Next() {
		ref, err := scanSubWorkflowRef(rows)
		if err != nil {
			return nil, fmt.Errorf("mysql/workflow: scan sub-workflow ref: %w", err)
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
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
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM workflows w "+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("mysql/workflow: count executions: %w", err)
	}

	//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
	rows, err := r.db.QueryContext(ctx, `
		SELECT w.workflow_id, w.schema_id, w.state, w.environment, COALESCE(LEFT(t.error, ?), ''), w.created_at, w.updated_at
		FROM workflows w LEFT JOIN execution_traces t ON t.workflow_id = w.workflow_id AND w.state = 'error'
		`+where+`
		ORDER BY w.id DESC
		LIMIT ? OFFSET ?
	`, append(append([]any{repositories.MaxListedError}, args...), size, offset)...)
	if err != nil {
		return nil, fmt.Errorf("mysql/workflow: find executions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := []repositories.ExecutionListItem{}
	ids := []any{}
	for rows.Next() {
		var item repositories.ExecutionListItem
		if scanErr := rows.Scan(&item.WorkflowID, &item.SchemaID, &item.State, &item.Environment, &item.Error, &item.CreatedAt, &item.UpdatedAt); scanErr != nil {
			return nil, fmt.Errorf("mysql/workflow: scan execution: %w", scanErr)
		}
		items = append(items, item)
		ids = append(ids, item.WorkflowID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/workflow: find executions: %w", err)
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
	add := func(cond string, values ...any) {
		conds = append(conds, cond)
		args = append(args, values...)
	}
	if filter.WorkflowID != "" {
		add("w.workflow_id = ?", filter.WorkflowID)
	}
	if filter.SchemaID != "" {
		add("w.schema_id = ?", filter.SchemaID)
	}
	if filter.ParentID != "" {
		add("w.workflow_id IN (SELECT s.child_workflow_id FROM sub_workflow_refs s WHERE s.parent_workflow_id = ?)", filter.ParentID)
	}
	if filter.Status != "" {
		add("w.state = ?", filter.Status)
	}
	if filter.Environment != "" {
		add("w.environment = ?", filter.Environment)
	}
	if !filter.From.IsZero() {
		add("w.created_at >= ?", filter.From.UTC())
	}
	if !filter.To.IsZero() {
		add("w.created_at <= ?", filter.To.UTC())
	}
	if filter.Error != "" {
		add(`w.state = 'error' AND w.workflow_id IN (
			SELECT e.workflow_id FROM execution_traces e WHERE LOCATE(LOWER(?), LOWER(e.error)) > 0)`, filter.Error)
	}
	for name, value := range filter.Metadata {
		add("w.workflow_id IN (SELECT m.workflow_id FROM run_metadata m WHERE m.name = ? AND m.value = ?)", name, value)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// FindRunMetadata returns what a workflow keeps for lists.
func (r *WorkflowRepository) FindRunMetadata(workflowID string) (map[string]string, error) {
	found, err := r.runMetadata(context.Background(), []any{workflowID})
	if err != nil {
		return nil, err
	}
	return found[workflowID], nil
}

// runMetadata returns the metadata of several workflows, by workflow ID.
func (r *WorkflowRepository) runMetadata(ctx context.Context, ids []any) (map[string]map[string]string, error) {
	found := make(map[string]map[string]string)
	if len(ids) == 0 {
		return found, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT workflow_id, name, value FROM run_metadata WHERE workflow_id IN (`+inPlaceholders(len(ids))+`)`, ids...) //nolint:gosec // only placeholders are added
	if err != nil {
		return nil, fmt.Errorf("mysql/workflow: find run metadata: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, name, value string
		if err := rows.Scan(&id, &name, &value); err != nil {
			return nil, fmt.Errorf("mysql/workflow: scan run metadata: %w", err)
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

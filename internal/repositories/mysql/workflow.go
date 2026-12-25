package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	driver "github.com/go-sql-driver/mysql"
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
}

// NewWorkflowRepository creates a new MySQL-backed WorkflowRepository.
func NewWorkflowRepository(db *sql.DB, store objectstore.ObjectStore) repositories.WorkflowRepository {
	return &WorkflowRepository{db: db, store: store, definitions: repositories.NewDefinitionCache(store)}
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
	var outputRef *string
	var pinnedVersion int
	// Only a replay is tied to the version it was made for (ADR-0080).
	err := r.db.QueryRowContext(ctx, `
		SELECT w.schema_id, w.state, w.output_ref, w.environment,
		       CASE WHEN e.workflow_id IS NULL THEN 0 ELSE COALESCE(w.schema_version, 0) END
		FROM workflows w LEFT JOIN execution_replays e ON e.workflow_id = w.workflow_id
		WHERE w.workflow_id = ?
	`, id).Scan(&schemaID, &state, &outputRef, &environment, &pinnedVersion)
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
		return fmt.Errorf("mysql/workflow: get output %q: %w", *outputRef, err)
	}
	var output map[string]any
	if err := json.Unmarshal(data, &output); err != nil {
		return fmt.Errorf("mysql/workflow: unmarshal output %q: %w", *outputRef, err)
	}
	wf.RestoreAggregatedOutput(output)
	return nil
}

// Save persists a workflow envelope to MySQL and output to the object store.
func (r *WorkflowRepository) Save(wf *workflow.Workflow) error {
	ctx := context.Background()
	wfID := wf.ID().String()

	outputRef, err := r.putOutput(ctx, wf)
	if err != nil {
		return err
	}

	// environment is set once at create and intentionally left out of the update clause:
	// later saves must not clobber the original scope (ADR-0031).
	// A workflow that ended belongs to no node, so any node can take a retry of it.
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO workflows (workflow_id, schema_id, state, output_ref, environment, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, NOW(6), NOW(6)) AS new
		ON DUPLICATE KEY UPDATE
			state = new.state,
			output_ref = new.output_ref,
			claimed_by = CASE WHEN new.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_by END,
			claimed_at = CASE WHEN new.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_at END,
			updated_at = NOW(6)
	`, wfID, wf.Schema().ID, wf.State().String(), outputRef, wf.Environment())
	if err != nil {
		return fmt.Errorf("mysql/workflow: save: %w", err)
	}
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
		return nil, fmt.Errorf("mysql/workflow: marshal output: %w", err)
	}
	if err := r.store.Put(ctx, key, data); err != nil {
		return nil, fmt.Errorf("mysql/workflow: put output: %w", err)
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
	err = withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, insertErr := tx.ExecContext(ctx, `
			INSERT INTO workflows (workflow_id, schema_id, schema_version, state, output_ref, environment, created_at, updated_at)
			VALUES (?, ?, (SELECT active_version FROM graph_schemas WHERE schema_id = ?), ?, ?, ?, NOW(6), NOW(6))
		`, wf.ID().String(), wf.Schema().ID, wf.Schema().ID, wf.State().String(), outputRef, wf.Environment()); insertErr != nil {
			return insertErr
		}
		if metadataErr := insertRunMetadata(ctx, tx, wf); metadataErr != nil {
			return metadataErr
		}
		return insertJournalEntries(ctx, tx, wf.ID().String(), entries, refs)
	})
	var mysqlErr *driver.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == errDuplicateEntry {
		return repositories.ErrWorkflowExists
	}
	if err != nil {
		return fmt.Errorf("mysql/workflow: create: %w", err)
	}
	wf.Journal().MarkPersisted()
	_, err = r.putOutput(ctx, wf)
	return err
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

// GetSnapshotRef returns the object store key of the execution snapshot.
func (r *WorkflowRepository) GetSnapshotRef(workflowID string) (string, error) {
	ctx := context.Background()
	var ref *string
	err := r.db.QueryRowContext(ctx,
		`SELECT snapshot_ref FROM workflows WHERE workflow_id = ?`, workflowID,
	).Scan(&ref)
	if err != nil {
		return "", fmt.Errorf("mysql/workflow: get snapshot ref: %w", err)
	}
	if ref == nil {
		return "", nil
	}
	return *ref, nil
}

// SetSnapshotRef records the object store key of the execution snapshot.
func (r *WorkflowRepository) SetSnapshotRef(workflowID string, snapshotRef string) error {
	ctx := context.Background()
	_, err := r.db.ExecContext(ctx,
		`UPDATE workflows SET snapshot_ref = ?, updated_at = NOW(6) WHERE workflow_id = ?`,
		snapshotRef, workflowID,
	)
	if err != nil {
		return fmt.Errorf("mysql/workflow: set snapshot ref: %w", err)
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
	if filter.SchemaID != "" {
		add("w.schema_id = ?", filter.SchemaID)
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

// insertRunMetadata stores what a new workflow keeps for lists.
func insertRunMetadata(ctx context.Context, tx *sql.Tx, wf *workflow.Workflow) error {
	for name, value := range wf.RunMetadata() {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO run_metadata (workflow_id, name, value) VALUES (?, ?, ?)`, wf.ID().String(), name, value); err != nil {
			return fmt.Errorf("mysql/workflow: save run metadata: %w", err)
		}
	}
	return nil
}

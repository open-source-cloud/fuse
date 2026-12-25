package sql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// A batch ends at the first of these, so its memory does not depend on how long the rows are.
	maxBatchRows  = 500
	maxBatchBytes = 4 << 20
	// markEvery is how much work a load may repeat after a crash. A mark after each batch would wait
	// on the object store thousands of times in a long load.
	markEvery = 5 * time.Second
	// maxLoadTime ends a load that hangs outside the database.
	maxLoadTime = 12 * time.Hour
)

// ErrRowCount is returned when a file does not have the rows its reference says
var ErrRowCount = errors.New("the file changed after it was written")

func loadRowsMetadata() workflow.FunctionMetadata {
	params := tableParams()
	for i := range params {
		switch params[i].Name {
		case "dataModel":
			params[i].Required = false
			params[i].Description = "Data model of a row, e.g. product or product@2. Default: the one in rowsFile"
		case "timeout":
			params[i].Description = "Timeout of each batch, in seconds"
		}
	}
	return metadata(append(params,
		param("rowsFile", "map", true, "The rowsFile output of the node that wrote the rows, such as sql/query or sheet/csv-read with output file", nil),
	), []workflow.ParameterSchema{
		param("count", "int", false, "Number of rows in the file, all saved", nil),
	})
}

// rowLoad saves the rows of a file in batches. Each batch is a transaction of its own.
type rowLoad struct {
	*modelTable
	pools *Pools
	input *workflow.FunctionInput
	files *files.Store
	ref   rowfile.Ref
	// markKey names a file with the number of rows that are committed. It belongs to this run of the
	// node, so a new run never trusts the mark of another file or table.
	markKey  string
	marked   int
	markedAt time.Time
}

// loadRows works outside the workflow's worker, since a large file takes minutes.
func (p *functions) loadRows(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	load, err := p.newLoad(execInfo)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	transport.Go(execInfo, func() {
		ctx, cancel := context.WithTimeout(execInfo.Context(), maxLoadTime)
		defer cancel()
		count, err := load.guarded(ctx)
		if err != nil {
			execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
			return
		}
		execInfo.Finish(workflow.NewFunctionSuccessOutput(map[string]any{"count": count}))
	})
	return workflow.NewFunctionResultAsync(), nil
}

func (p *functions) newLoad(execInfo *workflow.ExecutionInfo) (*rowLoad, error) {
	input := execInfo.Input
	ref, err := rowfile.ParseRef(input.Get("rowsFile"))
	if err != nil {
		return nil, err
	}
	if input.GetStr("dataModel") == "" {
		input.Set("dataModel", ref.DataModel)
	}
	t, err := p.target(input)
	if err != nil {
		return nil, err
	}
	return &rowLoad{
		modelTable: t, pools: p.Pools, input: input, files: p.files, ref: ref,
		markKey: rowfile.TempKey(execInfo, ".mark"), markedAt: time.Now(),
	}, nil
}

// guarded turns a panic into an error: in a goroutine it would stop the engine.
func (l *rowLoad) guarded(ctx context.Context) (count int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("load rows failed: %v", r)
		}
	}()
	return l.run(ctx)
}

func (l *rowLoad) run(ctx context.Context) (int, error) {
	done, err := l.readMark(ctx)
	if err != nil {
		return 0, err
	}
	l.marked = done
	if err := l.checkTable(ctx); err != nil {
		return 0, err
	}
	batch := newRowBatch()
	last := done
	commit := func() error {
		if len(batch.rows) == 0 {
			return nil
		}
		if err := l.saveBatch(ctx, batch.rows); err != nil {
			return fmt.Errorf("rows %d to %d: %w", done+1, last, err)
		}
		done = last
		batch = newRowBatch()
		if time.Since(l.markedAt) >= markEvery {
			l.mark(ctx, done)
		}
		return nil
	}
	err = rowfile.Read(ctx, l.files, l.ref, done, func(line int, object map[string]any) error {
		row, err := l.readRow(object)
		if err != nil {
			return fmt.Errorf("row %d does not fit the data model %s: %w", line, l.model.Model.ID, err)
		}
		key, err := l.keyOf(row)
		if err != nil {
			return fmt.Errorf("row %d: %w", line, err)
		}
		batch.add(key, row)
		last = line
		if batch.full() {
			return commit()
		}
		return nil
	})
	if err == nil {
		err = commit()
	}
	if err == nil && l.ref.Count > 0 && l.ref.Count != done {
		err = fmt.Errorf("%w: it has %d rows and rowsFile says %d", ErrRowCount, done, l.ref.Count)
	}
	if done > l.marked {
		// A retry of the node goes on from here.
		l.mark(context.WithoutCancel(ctx), done)
	}
	return done, err
}

// checkTable looks for the unique index once, before the first batch.
func (l *rowLoad) checkTable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return l.checkUnique(ctx, tx)
}

func (l *rowLoad) saveBatch(ctx context.Context, rows []savedRow) error {
	// Asking for the pool again keeps it from being closed as idle during a long load.
	db, err := l.pools.get(l.input.GetStr("driver"), l.input.GetStr("dsn"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := l.write(ctx, tx, rows); err != nil {
		return err
	}
	return tx.Commit()
}

func (l *rowLoad) readMark(ctx context.Context) (int, error) {
	data, err := l.files.Get(ctx, l.markKey)
	if errors.Is(err, files.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(string(data))
}

// mark records how many rows are committed. A failure does not stop the load: a run that goes on
// from an older mark only saves some rows again.
func (l *rowLoad) mark(ctx context.Context, done int) {
	l.markedAt = time.Now()
	if _, err := l.files.Put(ctx, l.markKey, []byte(strconv.Itoa(done))); err == nil {
		l.marked = done
	}
}

// rowBatch is the rows of the next transaction. A row replaces an earlier one with its key, as it
// would in a later batch, because one statement cannot save the same key twice.
type rowBatch struct {
	rows  []savedRow
	byKey map[string]int
	bytes int
}

func newRowBatch() *rowBatch {
	return &rowBatch{byKey: map[string]int{}}
}

func (b *rowBatch) add(key string, row savedRow) {
	b.bytes += row.size()
	if at, twice := b.byKey[key]; twice {
		b.rows[at] = row
		return
	}
	b.byKey[key] = len(b.rows)
	b.rows = append(b.rows, row)
}

func (b *rowBatch) full() bool {
	return len(b.rows) >= maxBatchRows || b.bytes >= maxBatchBytes
}

// size estimates the memory of the values.
func (r savedRow) size() int {
	n := valuesSize(r.values)
	for _, items := range r.lists {
		for _, values := range items {
			n += valuesSize(values)
		}
	}
	return n
}

func valuesSize(values []any) int {
	n := 16 * len(values)
	for _, v := range values {
		if text, ok := v.(string); ok {
			n += len(text)
		}
	}
	return n
}

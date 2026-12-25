package sql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// Both databases take up to 65535 values in one statement.
	maxStatementValues = 60_000
	maxStatementRows   = 500
	// maxLookupRows is how many keys one statement turns into ids.
	maxLookupRows = 200
)

// ErrSameKey is returned when two rows of one save have the same key, so one would undo the other
var ErrSameKey = errors.New("two rows have the same key")

func saveRowsMetadata() workflow.FunctionMetadata {
	return metadata(append(tableParams(),
		param("rows", "[]map", true, "Objects of the data model. A name with dots, such as address.city, also works", nil),
	), []workflow.ParameterSchema{
		param("count", "int", false, "Number of rows saved", nil),
	})
}

// savedRow is a row ready to be bound to a statement.
type savedRow struct {
	values []any
	lists  [][][]any
	id     any
}

// saveRows inserts the rows whose key is new and updates the others, all of them or none.
func (p *functions) saveRows(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	t, err := p.target(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	rows, err := t.read(execInfo.Input.Get("rows"))
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	defer cancel()
	if err := t.save(ctx, rows); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"count": len(rows)}), nil
}

// read checks every row before anything is written.
func (t *modelTable) read(input any) ([]savedRow, error) {
	list, ok := input.([]any)
	if maps, isMaps := input.([]map[string]any); isMaps {
		ok = true
		for _, m := range maps {
			list = append(list, m)
		}
	}
	if !ok {
		return nil, fmt.Errorf("%w: rows must be a list of objects", ErrBadList)
	}
	if len(list) > maxLimit {
		return nil, fmt.Errorf("%w: rows has %d items, save at most %d at a time", ErrBadList, len(list), maxLimit)
	}
	rows := make([]savedRow, len(list))
	keys := make(map[string]int, len(list))
	for i, item := range list {
		row, err := t.readRow(item)
		if err != nil {
			return nil, fmt.Errorf("row %d does not fit the data model %s: %w", i+1, t.model.Model.ID, err)
		}
		key, err := t.keyOf(row)
		if err != nil {
			return nil, err
		}
		if first, twice := keys[key]; twice {
			return nil, fmt.Errorf("%w: rows %d and %d, %s", ErrSameKey, first+1, i+1, key)
		}
		keys[key] = i
		rows[i] = row
	}
	return rows, nil
}

func (t *modelTable) readRow(item any) (savedRow, error) {
	object, ok := item.(map[string]any)
	if !ok {
		return savedRow{}, errors.New("it is not an object")
	}
	shaped, err := t.model.Shape(object)
	if err != nil {
		return savedRow{}, err
	}
	var row savedRow
	if row.values, row.lists, err = t.table.Split(shaped); err != nil {
		return savedRow{}, err
	}
	if err := t.bind(row.values, t.columns); err != nil {
		return savedRow{}, err
	}
	for i, items := range row.lists {
		for _, values := range items {
			if err := t.bind(values, t.children[i].columns); err != nil {
				return savedRow{}, fmt.Errorf("%s: %w", t.children[i].list.Name(), err)
			}
		}
	}
	if t.ownID {
		row.id = row.values[t.key[0]]
	}
	return row, nil
}

func (t *modelTable) keyOf(row savedRow) (string, error) {
	values := make([]any, len(t.key))
	for i, at := range t.key {
		values[i] = row.values[at]
	}
	key, err := json.Marshal(values)
	return string(key), err
}

// bind turns the values of a row into what both drivers take for the type of each column.
func (t *modelTable) bind(values []any, columns []tableColumn) error {
	for i, v := range values {
		bound, err := t.bindValue(v, columns[i].field)
		if err != nil {
			return fmt.Errorf("%s: %w", columns[i].name, err)
		}
		values[i] = bound
	}
	return nil
}

func (t *modelTable) bindValue(v any, f datamodel.Field) (any, error) {
	switch value := v.(type) {
	case nil:
		return nil, nil
	case float64:
		if f.Type == jsonInteger {
			return int64(value), nil
		}
	case uint64:
		// Numbers past the largest BIGINT are refused by the database, not wrapped.
		return strconv.FormatUint(value, 10), nil
	case string:
		if f.Format == formatDateTime {
			return time.Parse(time.RFC3339Nano, value)
		}
		if whole, _, ok := f.Decimal(); ok && whole == 0 && t.mysql {
			return value, fitsAnyDecimal(value)
		}
	}
	return v, nil
}

// fitsAnyDecimal refuses what MySQL would round without an error.
func fitsAnyDecimal(value string) error {
	whole, decimals, _ := strings.Cut(strings.TrimPrefix(value, "-"), ".")
	if len(whole) > anyWhole || len(strings.TrimRight(decimals, "0")) > anyDecimals {
		return fmt.Errorf("%s has more than %d digits before the point or %d after it", value, anyWhole, anyDecimals)
	}
	return nil
}

func (t *modelTable) save(ctx context.Context, rows []savedRow) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := t.checkUnique(ctx, tx); err != nil {
		return err
	}
	if err := t.write(ctx, tx, rows); err != nil {
		return err
	}
	return tx.Commit()
}

// write saves rows with different keys.
func (t *modelTable) write(ctx context.Context, tx *sql.Tx, rows []savedRow) error {
	for chunk := range chunks(rows, min(maxStatementRows, maxStatementValues/len(t.columns))) {
		if err := t.upsert(ctx, tx, chunk); err != nil {
			return err
		}
	}
	if len(t.children) > 0 {
		for chunk := range chunks(rows, maxLookupRows) {
			if err := t.saveLists(ctx, tx, chunk); err != nil {
				return err
			}
		}
	}
	return nil
}

func chunks[T any](list []T, size int) func(yield func([]T) bool) {
	return func(yield func([]T) bool) {
		for len(list) > 0 {
			n := min(size, len(list))
			if !yield(list[:n]) {
				return
			}
			list = list[n:]
		}
	}
}

func (t *modelTable) upsert(ctx context.Context, tx *sql.Tx, rows []savedRow) error {
	b := t.insertInto(t.name, t.quoteAll(t.columns))
	for _, row := range rows {
		b.row(row.values)
	}
	names := t.quoteAll(t.columns)
	var sets []string
	for i, name := range names {
		if t.isKey(i) {
			continue
		}
		if t.mysql {
			// VALUES() also works on MariaDB, which has no row alias.
			sets = append(sets, name+" = VALUES("+name+")")
		} else {
			sets = append(sets, name+" = EXCLUDED."+name)
		}
	}
	key := t.quoteAll(t.keyColumns())
	switch {
	case t.mysql && len(sets) == 0:
		b.text(" ON DUPLICATE KEY UPDATE " + key[0] + " = " + key[0])
	case t.mysql:
		b.text(" ON DUPLICATE KEY UPDATE " + strings.Join(sets, ", "))
	case len(sets) == 0:
		b.text(" ON CONFLICT (" + strings.Join(key, ", ") + ") DO NOTHING")
	default:
		b.text(" ON CONFLICT (" + strings.Join(key, ", ") + ") DO UPDATE SET " + strings.Join(sets, ", "))
	}
	return b.exec(ctx, tx, "save rows")
}

func (l *layout) isKey(column int) bool {
	for _, at := range l.key {
		if at == column {
			return true
		}
	}
	return false
}

// saveLists replaces the items of the rows' lists.
func (t *modelTable) saveLists(ctx context.Context, tx *sql.Tx, rows []savedRow) error {
	if !t.ownID {
		if err := t.findIDs(ctx, tx, rows); err != nil {
			return err
		}
	}
	for i, child := range t.children {
		old := t.statement("DELETE FROM " + t.path(child.name) + " WHERE " + t.quote(t.parentColumn()) + " IN (")
		for n, row := range rows {
			if n > 0 {
				old.text(", ")
			}
			old.value(row.id)
		}
		old.text(")")
		if err := old.exec(ctx, tx, "clear "+child.name); err != nil {
			return err
		}
		var items [][]any
		for _, row := range rows {
			for position, values := range row.lists[i] {
				items = append(items, append([]any{row.id, position}, values...))
			}
		}
		columns := append([]string{t.quote(t.parentColumn()), t.quote(positionColumn)}, t.quoteAll(child.columns)...)
		for chunk := range chunks(items, min(maxStatementRows, maxStatementValues/len(columns))) {
			b := t.insertInto(child.name, columns)
			for _, values := range chunk {
				b.row(values)
			}
			if err := b.exec(ctx, tx, "save "+child.name); err != nil {
				return err
			}
		}
	}
	return nil
}

// findIDs reads the id of each row by its key.
func (t *modelTable) findIDs(ctx context.Context, tx *sql.Tx, rows []savedRow) error {
	b := t.statement("")
	key := t.keyColumns()
	for n, row := range rows {
		if n > 0 {
			b.text(" UNION ALL ")
		}
		b.text("SELECT " + strconv.Itoa(n) + ", " + t.quote(generatedID) + " FROM " + t.path(t.name) + " WHERE ")
		for i, c := range key {
			if i > 0 {
				b.text(" AND ")
			}
			b.text(t.quote(c.name) + " = ")
			b.value(row.values[t.key[i]])
		}
	}
	found, err := tx.QueryContext(ctx, b.sql.String(), b.args...)
	if err != nil {
		return fmt.Errorf("find saved rows: %w", err)
	}
	defer func() { _ = found.Close() }()
	for found.Next() {
		var n int
		var id int64
		if err := found.Scan(&n, &id); err != nil {
			return fmt.Errorf("find saved rows: %w", err)
		}
		rows[n].id = id
	}
	if err := found.Err(); err != nil {
		return fmt.Errorf("find saved rows: %w", err)
	}
	for _, row := range rows {
		if row.id == nil {
			return errors.New("find saved rows: a row that was just saved is not there")
		}
	}
	return nil
}

// statement builds SQL whose values are always bound.
type statement struct {
	sql   strings.Builder
	args  []any
	mysql bool
	rows  int
}

func (t *modelTable) statement(start string) *statement {
	s := &statement{mysql: t.mysql}
	s.text(start)
	return s
}

func (t *modelTable) insertInto(table string, columns []string) *statement {
	return t.statement("INSERT INTO " + t.path(table) + " (" + strings.Join(columns, ", ") + ") VALUES ")
}

func (s *statement) text(sql string) {
	s.sql.WriteString(sql)
}

func (s *statement) value(v any) {
	s.args = append(s.args, v)
	if s.mysql {
		s.text("?")
		return
	}
	s.text("$" + strconv.Itoa(len(s.args)))
}

func (s *statement) row(values []any) {
	if s.rows > 0 {
		s.text(", ")
	}
	s.rows++
	s.text("(")
	for i, v := range values {
		if i > 0 {
			s.text(", ")
		}
		s.value(v)
	}
	s.text(")")
}

func (s *statement) exec(ctx context.Context, tx *sql.Tx, what string) error {
	if _, err := tx.ExecContext(ctx, s.sql.String(), s.args...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

package sql

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// mysqlTimeout tells MySQL when to give up on a query. MariaDB reads it as a comment.
func mysqlTimeout(deadline time.Time) string {
	left := max(time.Until(deadline).Milliseconds(), 1)
	return "/*+ MAX_EXECUTION_TIME(" + strconv.FormatInt(left, 10) + ") */ "
}

const (
	defaultPage   = 100
	maxPage       = 1000
	maxSortFields = 10
	// maxListItems caps the items of all lists in one page.
	maxListItems = 100_000
)

// ErrTableSetup is wrapped when the name, key, data model or connection of a table cannot be used
var ErrTableSetup = errors.New("cannot read this table")

// ErrTooManyItems is returned when the lists of a page have more items than fit in one answer
var ErrTooManyItems = fmt.Errorf("the lists of these rows have more than %d items: ask for fewer rows, or leave the lists out with select", maxListItems)

type (
	// FindQuery says which rows of a table to read (ADR-0087).
	FindQuery struct {
		// Where is the filter: {"code": {"startsWith": "84"}, "or": [...]}.
		Where map[string]any `json:"where,omitempty"`
		// Select lists the fields, objects and lists to return. All of them when empty.
		Select []string    `json:"select,omitempty"`
		Sort   []SortField `json:"sort,omitempty"`
		Limit  int         `json:"limit,omitempty"`
		// Cursor is NextCursor of the page before.
		Cursor string `json:"cursor,omitempty"`
		// Total also counts all rows that fit the filter.
		Total bool `json:"total,omitempty"`
	}

	// SortField is a field to sort by.
	SortField struct {
		Field string `json:"field"`
		Desc  bool   `json:"desc,omitempty"`
	}

	// Page is what a query found.
	Page struct {
		Rows []any `json:"rows"`
		// NextCursor is empty on the last page.
		NextCursor string `json:"nextCursor,omitempty"`
		Total      *int64 `json:"total,omitempty"`
	}

	// TableSource names a table and the data model of its rows.
	TableSource struct {
		Driver string
		DSN    string
		Table  string
		Model  *datamodel.Compiled
		Key    []string
	}
)

// ParseFindQuery reads a query written as JSON. Whole numbers of any size stay exact.
func ParseFindQuery(document []byte) (FindQuery, error) {
	var q FindQuery
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&q); err != nil {
		return q, badQuery("%w", err)
	}
	if decoder.More() {
		return q, badQuery("more than one JSON value")
	}
	q.Where, _ = datamodel.PlainNumbers(q.Where).(map[string]any)
	return q, nil
}

// CheckTable reports whether the objects of a model can be read from a table with this name and key.
func CheckTable(driver, table string, model *datamodel.Compiled, key []string) error {
	if _, err := driverName(driver); err != nil {
		return err
	}
	_, err := newLayout(isMySQL(driver), table, model, key)
	return err
}

// Find reads a page of rows.
func Find(ctx context.Context, from TableSource, q FindQuery) (*Page, error) {
	l, err := newLayout(isMySQL(from.Driver), from.Table, from.Model, from.Key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTableSetup, err)
	}
	db, err := defaultPools.get(from.Driver, from.DSN)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTableSetup, err)
	}
	t := &modelTable{request: request{driver: from.Driver, db: db}, layout: l, model: from.Model}
	return t.find(ctx, q)
}

func findRowsMetadata() workflow.FunctionMetadata {
	params := slices.DeleteFunc(tableParams(), func(p workflow.ParameterSchema) bool { return p.Name == "readOnly" })
	return metadata(append(params,
		param("where", "map", false, "Filter, e.g. {\"code\": {\"startsWith\": \"84\"}}. Every row when empty", nil),
		param("select", "[]string", false, "Fields to return. All of them when empty", nil),
		param("sort", "[]map", false, "Fields to sort by, e.g. [{\"field\": \"validFrom\", \"desc\": true}]", nil),
		param("limit", "int", false, "Rows of a page, up to 1000", defaultPage),
		param("cursor", "string", false, "nextCursor of the page before", nil),
		param("total", "bool", false, "Also count all rows that fit the filter", false),
	), []workflow.ParameterSchema{
		param("rows", "[]map", false, "Objects of the data model", nil),
		param("count", "int", false, "Number of rows in this page", nil),
		param("nextCursor", "string", false, "Set as cursor to read the next page. Empty on the last one", nil),
		param("total", "int", false, "All rows that fit the filter, when asked for", nil),
	})
}

func (p *functions) findRows(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	t, err := p.openTable(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	q, err := findInput(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	defer cancel()
	page, err := t.find(ctx, q)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	output := map[string]any{"rows": page.Rows, "count": len(page.Rows), "nextCursor": page.NextCursor}
	if page.Total != nil {
		output["total"] = *page.Total
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

func findInput(input *workflow.FunctionInput) (FindQuery, error) {
	given := map[string]any{"limit": input.GetInt("limit"), "cursor": input.GetStr("cursor"), "total": boolInput(input, "total")}
	for _, name := range []string{"where", "select", "sort"} {
		if v := input.Get(name); v != nil {
			given[name] = v
		}
	}
	document, err := json.Marshal(given)
	if err != nil {
		return FindQuery{}, badQuery("%w", err)
	}
	return ParseFindQuery(document)
}

// finder reads one page. columns are what the statement returns, some only for the cursor.
type finder struct {
	*modelTable
	query   FindQuery
	columns []tableColumn
	// selected says which columns the caller asked for.
	selected []bool
	lists    []int
	order    []orderColumn
	after    []any
}

type orderColumn struct {
	tableColumn
	desc bool
	// at is the index of the column in what the statement returns.
	at int
}

func (t *modelTable) find(ctx context.Context, q FindQuery) (*Page, error) {
	f := &finder{modelTable: t, query: q, columns: t.columns}
	if err := f.prepare(); err != nil {
		return nil, err
	}
	// The filter is checked before the database is asked for anything.
	rows, err := f.rowsStatement(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := t.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	page := &Page{Rows: []any{}}
	found, err := readValues(ctx, tx, rows, len(f.columns)+1)
	if err != nil {
		return nil, fmt.Errorf("find rows: %w", err)
	}
	if len(found) > f.query.Limit {
		found = found[:f.query.Limit]
		if page.NextCursor, err = f.cursor(found[len(found)-1]); err != nil {
			return nil, err
		}
	}
	objects, err := f.objects(ctx, tx, found)
	if err != nil {
		return nil, err
	}
	for _, object := range objects {
		page.Rows = append(page.Rows, object)
	}
	if q.Total {
		total, err := f.count(ctx, tx)
		if err != nil {
			return nil, err
		}
		page.Total = &total
	}
	return page, nil
}

func (f *finder) prepare() error {
	switch {
	case f.query.Limit < 0 || f.query.Limit > maxPage:
		return badQuery("limit must be between 1 and %d", maxPage)
	case f.query.Limit == 0:
		f.query.Limit = defaultPage
	}
	if err := f.choose(); err != nil {
		return err
	}
	if err := f.sort(); err != nil {
		return err
	}
	return f.readCursor()
}

// choose finds the columns and lists that select names.
func (f *finder) choose() error {
	f.selected = make([]bool, len(f.columns))
	chosen := make([]bool, len(f.children))
	if len(f.query.Select) == 0 {
		for i := range f.selected {
			f.selected[i] = true
		}
		for i := range chosen {
			chosen[i] = true
		}
	}
	for _, name := range f.query.Select {
		found, inside := false, strings.Split(name, ".")
		for i, c := range f.columns {
			if c.field.Name() == name || datamodel.HasPrefix(c.field.Path, inside) {
				f.selected[i], found = true, true
			}
		}
		for i, child := range f.children {
			if child.list.Name() == name || datamodel.HasPrefix(child.list.Path, inside) {
				chosen[i], found = true, true
			}
		}
		if !found {
			return badQuery("select has the unknown field %s. The fields are %s", name, f.scope().names())
		}
	}
	for i, ok := range chosen {
		if ok {
			f.lists = append(f.lists, i)
		}
	}
	return nil
}

func (f *finder) scope() filterScope {
	return filterScope{alias: mainAlias, columns: f.columns, lists: f.children}
}

// sort adds the key after the fields asked for, so that no two rows are in the same place.
func (f *finder) sort() error {
	if len(f.query.Sort) > maxSortFields {
		return badQuery("sort has more than %d fields", maxSortFields)
	}
	used := map[int]bool{}
	for _, s := range f.query.Sort {
		at := slices.IndexFunc(f.columns, func(c tableColumn) bool { return c.field.Name() == s.Field })
		if at < 0 {
			return badQuery("sort has the unknown field %s, or it is a list", s.Field)
		}
		if used[at] {
			return badQuery("sort has %s twice", s.Field)
		}
		used[at] = true
		f.order = append(f.order, orderColumn{tableColumn: f.columns[at], desc: s.Desc, at: at})
	}
	for _, at := range f.key {
		if !used[at] {
			f.order = append(f.order, orderColumn{tableColumn: f.columns[at], at: at})
		}
	}
	return nil
}

// pageCursor is the place of a row: its values in the order of the sort.
type pageCursor struct {
	Sort   string `json:"s"`
	Values []any  `json:"v"`
}

func (f *finder) sortName() string {
	names := make([]string, len(f.order))
	for i, o := range f.order {
		names[i] = o.field.Name()
		if o.desc {
			names[i] = "-" + names[i]
		}
	}
	return strings.Join(names, ",")
}

func (f *finder) cursor(last []any) (string, error) {
	c := pageCursor{Sort: f.sortName(), Values: make([]any, len(f.order))}
	for i, o := range f.order {
		if last[o.at] == nil {
			continue
		}
		read, err := o.field.Read(last[o.at])
		if err != nil {
			return "", fmt.Errorf("%s: %w", o.field.Name(), err)
		}
		c.Values[i] = read
	}
	text, err := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(text), err
}

func (f *finder) readCursor() error {
	if f.query.Cursor == "" {
		return nil
	}
	text, err := base64.RawURLEncoding.DecodeString(f.query.Cursor)
	if err != nil {
		return badQuery("cursor must be the nextCursor of the page before")
	}
	var c pageCursor
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&c); err != nil {
		return badQuery("cursor must be the nextCursor of the page before")
	}
	if c.Sort != f.sortName() || len(c.Values) != len(f.order) {
		return badQuery("cursor comes from a query with another sort")
	}
	f.after, _ = datamodel.PlainNumbers(c.Values).([]any)
	return nil
}

func (f *finder) rowsStatement(ctx context.Context) (*statement, error) {
	b := f.statement("SELECT ")
	if deadline, ok := ctx.Deadline(); ok && f.mysql {
		// MySQL goes on with a query whose caller left, unless it has a limit of its own.
		b.text(mysqlTimeout(deadline))
	}
	if len(f.lists) > 0 {
		b.text(mainAlias + "." + f.quote(generatedID))
	} else {
		b.text("NULL")
	}
	for i, c := range f.columns {
		b.text(", ")
		if f.needs(i) {
			b.text(mainAlias + "." + f.quote(c.name))
		} else {
			b.text("NULL")
		}
	}
	if err := f.fromWhere(b); err != nil {
		return nil, err
	}
	if len(f.after) > 0 {
		b.text(" AND ")
		if err := f.afterCursor(b); err != nil {
			return nil, err
		}
	}
	b.text(" ORDER BY ")
	for i, o := range f.order {
		if i > 0 {
			b.text(", ")
		}
		column := mainAlias + "." + f.quote(o.name)
		if o.field.Nullable {
			// The databases disagree on where null goes. Here it is always last.
			b.text(column + " IS NULL, ")
		}
		b.text(column)
		if o.desc {
			b.text(" DESC")
		}
	}
	b.text(" LIMIT " + strconv.Itoa(f.query.Limit+1))
	return b, nil
}

func (f *finder) needs(column int) bool {
	return f.selected[column] || slices.ContainsFunc(f.order, func(o orderColumn) bool { return o.at == column })
}

func (f *finder) fromWhere(b *statement) error {
	b.text(" FROM " + f.path(f.name) + " " + mainAlias + " WHERE ")
	w := &filterWriter{statement: b, table: f.modelTable}
	return w.where(f.query.Where, f.scope(), 0)
}

// afterCursor keeps the rows after the last one: a later first field, or the same first field and a
// later second one, and so on.
func (f *finder) afterCursor(b *statement) error {
	w := &filterWriter{statement: b, table: f.modelTable}
	b.text("(")
	for i, o := range f.order {
		if i > 0 {
			b.text(" OR ")
		}
		b.text("(")
		for n, same := range f.order[:i] {
			column := mainAlias + "." + f.quote(same.name)
			if f.after[n] == nil {
				b.text(column + " IS NULL AND ")
				continue
			}
			b.text(column + " = ")
			if err := w.bound(same.field, f.after[n]); err != nil {
				return err
			}
			b.text(" AND ")
		}
		if err := f.later(w, o, f.after[i]); err != nil {
			return err
		}
		b.text(")")
	}
	b.text(")")
	return nil
}

func (f *finder) later(w *filterWriter, o orderColumn, value any) error {
	if value == nil {
		// Nulls are last, so nothing comes after one.
		w.text("FALSE")
		return nil
	}
	column, sign := mainAlias+"."+f.quote(o.name), " > "
	if o.desc {
		sign = " < "
	}
	w.text("(" + column + sign)
	if err := w.bound(o.field, value); err != nil {
		return err
	}
	if o.field.Nullable {
		w.text(" OR " + column + " IS NULL")
	}
	w.text(")")
	return nil
}

func (f *finder) count(ctx context.Context, tx *sql.Tx) (int64, error) {
	b := f.statement("SELECT ")
	if deadline, ok := ctx.Deadline(); ok && f.mysql {
		b.text(mysqlTimeout(deadline))
	}
	b.text("COUNT(*)")
	if err := f.fromWhere(b); err != nil {
		return 0, err
	}
	var total int64
	if err := tx.QueryRowContext(ctx, b.sql.String(), b.args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("count rows: %w", err)
	}
	return total, nil
}

// objects turns rows into objects of the model. The first value of each row is its id.
func (f *finder) objects(ctx context.Context, tx *sql.Tx, rows [][]any) ([]map[string]any, error) {
	fields := make([]datamodel.Field, len(f.columns))
	for i, c := range f.columns {
		fields[i] = c.field
		if !f.selected[i] {
			// Read only for the cursor.
			fields[i].AcceptsNull = false
		}
	}
	objects := make([]map[string]any, len(rows))
	places := make(map[string]int, len(rows))
	for i, row := range rows {
		values := slices.Clone(row[:len(f.columns)])
		for n := range values {
			if !f.selected[n] {
				values[n] = nil
			}
		}
		object, err := datamodel.Join(values, fields)
		if err != nil {
			return nil, fmt.Errorf("read rows: %w", err)
		}
		objects[i] = object
		places[fmt.Sprint(row[len(f.columns)])] = i
	}
	if len(rows) == 0 {
		return objects, nil
	}
	left := maxListItems
	for _, at := range f.lists {
		if err := f.items(ctx, tx, f.children[at], rows, objects, places, &left); err != nil {
			return nil, err
		}
	}
	return objects, nil
}

func (f *finder) items(ctx context.Context, tx *sql.Tx, child childTable, rows [][]any, objects []map[string]any, places map[string]int, left *int) error {
	for _, object := range objects {
		datamodel.Put(object, child.list.Path, []any{})
	}
	parent := f.quote(f.parentColumn())
	b := f.statement("SELECT " + strings.Join(append([]string{parent}, f.quoteAll(child.columns)...), ", ") +
		" FROM " + f.path(child.name) + " WHERE " + parent + " IN (")
	for i, row := range rows {
		if i > 0 {
			b.text(", ")
		}
		b.value(row[len(f.columns)])
	}
	b.text(") ORDER BY " + parent + ", " + f.quote(positionColumn) + " LIMIT " + strconv.Itoa(*left+1))
	found, err := readValues(ctx, tx, b, len(child.columns)+1)
	if err != nil {
		return fmt.Errorf("find %s: %w", child.list.Name(), err)
	}
	if *left -= len(found); *left < 0 {
		return ErrTooManyItems
	}
	lists := make([][]any, len(objects))
	for _, values := range found {
		item, err := readItem(child.list, values[:len(child.columns)])
		if err != nil {
			return fmt.Errorf("read %s: %w", child.list.Name(), err)
		}
		if i, ok := places[fmt.Sprint(values[len(child.columns)])]; ok {
			lists[i] = append(lists[i], item)
		}
	}
	for i, list := range lists {
		if len(list) > 0 {
			datamodel.Put(objects[i], child.list.Path, list)
		}
	}
	return nil
}

func readItem(list datamodel.List, values []any) (any, error) {
	if len(list.Fields) == 1 && len(list.Fields[0].Path) == 0 {
		if values[0] == nil {
			return nil, nil
		}
		return list.Fields[0].Read(values[0])
	}
	return datamodel.Join(values, list.Fields)
}

// readValues runs a statement whose first column is an id, which it moves to the end of each row.
func readValues(ctx context.Context, tx *sql.Tx, b *statement, columns int) (out [][]any, err error) {
	rows, err := tx.QueryContext(ctx, b.sql.String(), b.args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		values := make([]any, columns)
		into := make([]any, columns)
		for i := range columns {
			into[i] = &values[(i+columns-1)%columns]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		for i, v := range values {
			values[i] = plainValue(v)
		}
		out = append(out, values)
	}
	return out, rows.Err()
}

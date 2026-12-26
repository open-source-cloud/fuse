package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	onChangeFail = "fail"
	onChangeAdd  = "add"
)

var (
	// ErrTableDiffers is returned when a table exists and is not what the data model asks for
	ErrTableDiffers = errors.New("the table differs from the data model")
	// ErrBadOnChange is returned for an unknown onChange
	ErrBadOnChange = errors.New("onChange must be fail or add")
	// ErrNoUniqueKey is returned when nothing in the database stops two rows with the same key
	ErrNoUniqueKey = errors.New("the table has no unique index on exactly the fields of key")
	// ErrBadList is returned when key or rows is not a list of the right values
	ErrBadList = errors.New("wrong list")
)

func tableParams() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		param("driver", "string", false, "Database engine: postgres (default) or mysql", DriverPostgres).OneOf(DriverPostgres, DriverMySQL),
		param("dsn", "string", true, "Connection string. Map it from a credential, never type it in the schema", nil),
		param("table", "string", true, "Name of the table, e.g. products or sales.products", nil),
		param("dataModel", "string", true, "Data model of a row, e.g. product or product@2", nil),
		param("key", "[]string", true, "Fields that identify a row, e.g. [\"code\"] or [\"code\", \"validFrom\"]", nil),
		param("timeout", "int", false, "Timeout in seconds", defaultTimeoutSeconds),
		param("readOnly", "bool", false, "Refuse to run. Map it from the credential to make a connection read-only", false),
	}
}

func createTableMetadata() workflow.FunctionMetadata {
	return metadata(append(tableParams(),
		param("onChange", "string", false, "When the table exists without some fields of the model: fail (default) or add the columns", onChangeFail).OneOf(onChangeFail, onChangeAdd),
		param("dryRun", "bool", false, "Only return the statements", false),
	), []workflow.ParameterSchema{
		param("created", "bool", false, "True when the table did not exist", nil),
		param("changes", "[]string", false, "What an existing table lacks", nil),
		param("statements", "[]string", false, "SQL that ran or, with dryRun, that would run", nil),
	})
}

// modelTable is a table and the data model of its rows, with an open connection.
type modelTable struct {
	request
	*layout
	model *datamodel.Compiled
}

func (p *functions) target(input *workflow.FunctionInput) (*modelTable, error) {
	if boolInput(input, "readOnly") {
		return nil, ErrReadOnly
	}
	return p.openTable(input)
}

func (p *functions) openTable(input *workflow.FunctionInput) (*modelTable, error) {
	reference := input.GetStr("dataModel")
	if strings.TrimSpace(reference) == "" {
		return nil, errors.New("dataModel is required")
	}
	key, err := textList(input, "key")
	if err != nil {
		return nil, err
	}
	model, err := p.model(reference)
	if err != nil {
		return nil, err
	}
	l, err := newLayout(isMySQL(input.GetStr("driver")), strings.TrimSpace(input.GetStr("table")), model, key)
	if err != nil {
		return nil, err
	}
	req, err := p.connection(input)
	return &modelTable{request: req, layout: l, model: model}, err
}

func textList(input *workflow.FunctionInput, name string) ([]string, error) {
	switch list := input.Get(name).(type) {
	case nil:
		return nil, nil
	case []string:
		return list, nil
	case []any:
		out := make([]string, len(list))
		for i, v := range list {
			text, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%w: %s must be a list of names", ErrBadList, name)
			}
			out[i] = text
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: %s must be a list of names", ErrBadList, name)
}

// createTable makes the tables of a data model, or finds what an existing table lacks. It never
// drops or changes a column.
func (p *functions) createTable(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	onChange := input.GetStr("onChange")
	if onChange == "" {
		onChange = onChangeFail
	}
	if onChange != onChangeFail && onChange != onChangeAdd {
		return workflow.NewFunctionResultError(ErrBadOnChange)
	}
	t, err := p.target(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	defer cancel()
	plan, err := t.plan(ctx)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if !boolInput(input, "dryRun") {
		if err := t.run(ctx, plan, onChange); err != nil {
			return workflow.NewFunctionResultError(err)
		}
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"created": plan.created, "changes": texts(plan.changes), "statements": texts(plan.statements),
	}), nil
}

func texts(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

// tablePlan is what brings the database to the data model.
type tablePlan struct {
	created    bool
	statements []string
	changes    []string
	// conflicts are differences that only a person can settle.
	conflicts []string
}

func (t *modelTable) run(ctx context.Context, plan *tablePlan, onChange string) error {
	if len(plan.conflicts) > 0 {
		return fmt.Errorf("%w: %s", ErrTableDiffers, strings.Join(plan.conflicts, "; "))
	}
	if len(plan.changes) > 0 && onChange != onChangeAdd {
		return fmt.Errorf("%w: %s. Set onChange to add, or change the table yourself", ErrTableDiffers, strings.Join(plan.changes, "; "))
	}
	for _, statement := range plan.statements {
		if _, err := t.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", firstLine(statement), err)
		}
	}
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSuffix(line, " (")
}

func (t *modelTable) plan(ctx context.Context) (*tablePlan, error) {
	tx, err := t.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	plan := &tablePlan{}
	existing, err := t.columnsOf(ctx, tx, t.name)
	if err != nil {
		return nil, err
	}
	if len(existing) == 0 {
		plan.created = true
		plan.statements = append(plan.statements, t.create())
	} else {
		plan.compare(t.layout, t.name, t.columns, existing)
		if _, ok := existing[generatedID]; !ok && len(t.children) > 0 {
			plan.conflicts = append(plan.conflicts, "the lists need a column id in "+t.name)
		}
		if err := t.checkUnique(ctx, tx); errors.Is(err, ErrNoUniqueKey) {
			plan.conflicts = append(plan.conflicts, err.Error())
		} else if err != nil {
			return nil, err
		}
	}
	for _, child := range t.children {
		if existing, err = t.columnsOf(ctx, tx, child.name); err != nil {
			return nil, err
		}
		if len(existing) > 0 {
			plan.compare(t.layout, child.name, child.columns, existing)
			continue
		}
		if !plan.created {
			plan.changes = append(plan.changes, "no table "+child.name)
		}
		plan.statements = append(plan.statements, t.createChild(child))
	}
	return plan, nil
}

func (p *tablePlan) compare(l *layout, table string, wanted []tableColumn, existing map[string]column) {
	for _, c := range wanted {
		found, ok := existing[strings.ToLower(c.name)]
		if !ok {
			p.changes = append(p.changes, "no column "+table+"."+c.name)
			p.statements = append(p.statements, l.addColumn(table, c))
			continue
		}
		if has, wants := kindOf(found), kindOfField(c.field); has != wants {
			p.conflicts = append(p.conflicts, fmt.Sprintf("%s.%s is %s and the model asks for %s", table, c.name, has, wants))
		} else if found.maxLength > 0 && (c.field.MaxLength == 0 || c.field.MaxLength > found.maxLength) && has == jsonString && c.field.Format == "" {
			p.conflicts = append(p.conflicts, fmt.Sprintf("%s.%s holds %d characters and the model allows more", table, c.name, found.maxLength))
		}
	}
}

// kindOf says what a column holds, in the words of a data model.
func kindOf(c column) string {
	if c.array {
		return jsonArray
	}
	s := valueSchema(c)
	switch {
	case len(s.Types) > 0:
		return "JSON"
	case s.Pattern != "":
		return kindDecimal
	case s.Format == formatDate || s.Format == formatDateTime:
		return s.Format
	}
	return s.Type
}

func kindOfField(f datamodel.Field) string {
	if _, _, ok := f.Decimal(); ok && f.Format == "" {
		return kindDecimal
	}
	if f.Format == formatDate || f.Format == formatDateTime {
		return f.Format
	}
	return f.Type
}

// columnsOf reads the columns of a table by lower case name. There are none when it does not exist.
func (t *modelTable) columnsOf(ctx context.Context, tx *sql.Tx, table string) (map[string]column, error) {
	read := postgresTableColumns
	if t.mysql {
		read = mysqlTableColumns
	}
	columns, _, err := read(ctx, tx, t.path(table))
	if err != nil {
		return nil, err
	}
	found := make(map[string]column, len(columns))
	for _, c := range columns {
		found[strings.ToLower(c.name)] = c
	}
	return found, nil
}

const (
	mysqlUniques = `
		SELECT index_name, column_name, sub_part IS NOT NULL FROM information_schema.statistics
		WHERE table_schema = COALESCE(NULLIF(?, ''), DATABASE()) AND table_name = ? AND non_unique = 0
			AND column_name IS NOT NULL`
	postgresUniques = `
		SELECT i.indexrelid::text, a.attname, false FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
		WHERE i.indrelid = to_regclass($1) AND i.indisunique AND i.indisvalid AND i.indpred IS NULL AND i.indexprs IS NULL`
)

// checkUnique makes sure the database itself keeps one row for each key. Without that MySQL would
// add the same rows again on every run.
func (t *modelTable) checkUnique(ctx context.Context, tx *sql.Tx) error {
	query, args := postgresUniques, []any{t.path(t.name)}
	if t.mysql {
		query, args = mysqlUniques, []any{t.schema, t.name}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read indexes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	indexes := map[string][]string{}
	for rows.Next() {
		var index, name string
		var partial bool
		if err := rows.Scan(&index, &name, &partial); err != nil {
			return fmt.Errorf("read indexes: %w", err)
		}
		if partial {
			name += " (only its start)"
		}
		indexes[index] = append(indexes[index], strings.ToLower(name))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read indexes: %w", err)
	}
	want := make([]string, len(t.key))
	for i, c := range t.keyColumns() {
		want[i] = strings.ToLower(c.name)
	}
	slices.Sort(want)
	for _, columns := range indexes {
		slices.Sort(columns)
		if slices.Equal(columns, want) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s (%s)", ErrNoUniqueKey, t.name, strings.Join(want, ", "))
}

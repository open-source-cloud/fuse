package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/open-source-cloud/fuse/internal/datamodel"
)

const (
	jsonObject  = "object"
	jsonArray   = "array"
	jsonString  = "string"
	jsonInteger = "integer"
	jsonNumber  = "number"
	jsonBoolean = "boolean"
	jsonNull    = "null"

	formatDate     = "date"
	formatDateTime = "date-time"
	formatUUID     = "uuid"
	kindDecimal    = "decimal"
)

var (
	// ErrTableOrSQL is returned when a description asks for both a table and a query, or neither
	ErrTableOrSQL = errors.New("give either table or sql")
	// ErrTableNotFound is returned when the table does not exist or the user cannot see it
	ErrTableNotFound = errors.New("table not found, or this database user cannot see it")
	// ErrColumnNames is returned when the columns of a query cannot be the fields of one object
	ErrColumnNames = errors.New("columns cannot be mapped to one object")
)

// DescribeRequest says which columns to describe: those of a table or of a query's result.
type DescribeRequest struct {
	Driver string
	DSN    string
	// Table may include its schema, as in sales.orders.
	Table string
	SQL   string
	Args  []any
}

// column is what the database says about one column, in the terms JSON Schema needs.
type column struct {
	name     string
	typ      string // lower case, without size: varchar, int, timestamptz
	unsigned bool
	// flag marks the types MySQL uses for true and false: TINYINT(1) and BIT(1).
	flag      bool
	array     bool
	nullable  bool
	maxLength int
	// whole and decimals are the digits of an exact number, 0 when the database does not say.
	whole, decimals int
	values          []string // of an enum
	comment         string
}

// Describe reads the columns of a table or query and returns the JSON Schema of one row, using the
// connection pools the sql functions share.
func Describe(ctx context.Context, req DescribeRequest) (*jsonschema.Schema, error) {
	return defaultPools.Describe(ctx, req)
}

// Describe reads the columns of a table or query and returns the JSON Schema of one row. It only
// reads, in a read-only transaction, under the rules of sql/query.
func (p *Pools) Describe(ctx context.Context, req DescribeRequest) (*jsonschema.Schema, error) {
	req.Table, req.SQL = strings.TrimSpace(req.Table), strings.TrimSpace(req.SQL)
	if (req.Table == "") == (req.SQL == "") {
		return nil, ErrTableOrSQL
	}
	if req.SQL != "" {
		if err := checkQuery(req.SQL); err != nil {
			return nil, err
		}
	}
	db, err := p.get(req.Driver, req.DSN)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var columns []column
	var comment string
	mysqlDriver := isMySQL(req.Driver)
	switch {
	case req.SQL != "":
		columns, err = queryColumns(ctx, cancel, tx, req)
	case mysqlDriver:
		columns, comment, err = mysqlTableColumns(ctx, tx, req.Table)
	default:
		columns, comment, err = postgresTableColumns(ctx, tx, req.Table)
	}
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("%s: %w", req.Table, ErrTableNotFound)
	}
	schema, err := rowSchema(columns)
	if err != nil {
		return nil, err
	}
	schema.Schema, schema.Title, schema.Description = "https://json-schema.org/draft/2020-12/schema", req.Table, comment
	return schema, nil
}

func isMySQL(driver string) bool {
	name, _ := driverName(driver)
	return name == DriverMySQL
}

func checkQuery(query string) error {
	if !isReadStatement(query) {
		return ErrNotAQuery
	}
	if writesFile(query) {
		return ErrIntoFile
	}
	return nil
}

func mysqlTableColumns(ctx context.Context, tx *sql.Tx, table string) ([]column, string, error) {
	schema, name := splitTable(table)
	rows, err := tx.QueryContext(ctx, `
		SELECT c.column_name, LOWER(c.data_type), c.column_type, c.is_nullable = 'YES',
			COALESCE(c.character_maximum_length, 0),
			COALESCE(c.numeric_precision - c.numeric_scale, 0), COALESCE(c.numeric_scale, 0), c.column_comment, t.table_comment
		FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = COALESCE(NULLIF(?, ''), DATABASE()) AND c.table_name = ?
		ORDER BY c.ordinal_position
	`, schema, name)
	if err != nil {
		return nil, "", fmt.Errorf("read columns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var columns []column
	var tableComment string
	for rows.Next() {
		var c column
		var columnType string
		var length int64
		if err := rows.Scan(&c.name, &c.typ, &columnType, &c.nullable, &length, &c.whole, &c.decimals, &c.comment, &tableComment); err != nil {
			return nil, "", fmt.Errorf("read columns: %w", err)
		}
		lower := strings.ToLower(columnType)
		c.unsigned = strings.Contains(lower, "unsigned")
		c.flag = strings.HasPrefix(lower, "tinyint(1)") || lower == "bit(1)"
		switch c.typ {
		case "char", "varchar":
			c.maxLength = int(length)
		case "enum":
			c.values = enumValues(columnType)
		}
		columns = append(columns, c)
	}
	return columns, tableComment, rows.Err()
}

// splitTable splits "schema.table" and takes off backticks.
func splitTable(table string) (schema, name string) {
	table = strings.ReplaceAll(table, "`", "")
	if before, after, ok := strings.Cut(table, "."); ok {
		return before, after
	}
	return "", table
}

// enumValues reads the values of a MySQL column type such as enum('a','it”s').
func enumValues(columnType string) []string {
	open, end := strings.Index(columnType, "'"), strings.LastIndex(columnType, "'")
	if open < 0 || end <= open {
		return nil
	}
	values := strings.Split(columnType[open+1:end], "','")
	for i := range values {
		values[i] = strings.ReplaceAll(values[i], "''", "'")
	}
	return values
}

// postgresColumns reads the catalog instead of information_schema to see through domains and to get
// the values of enums. For an array it describes the element.
const postgresColumns = `
	SELECT a.attname, COALESCE(e.typname, t.typname), t.typcategory = 'A', NOT (a.attnotnull OR d.typnotnull),
		CASE WHEN t.typname IN ('varchar', 'bpchar') THEN
			GREATEST(CASE WHEN d.typtype = 'd' THEN d.typtypmod ELSE a.atttypmod END - 4, 0) ELSE 0 END,
		CASE WHEN t.typname = 'numeric' THEN
			GREATEST(CASE WHEN d.typtype = 'd' THEN d.typtypmod ELSE a.atttypmod END - 4, 0) ELSE 0 END,
		COALESCE((SELECT string_agg(l.enumlabel, E'\x01' ORDER BY l.enumsortorder)
			FROM pg_enum l WHERE l.enumtypid = COALESCE(e.oid, t.oid)), ''),
		COALESCE(col_description(a.attrelid, a.attnum), ''),
		COALESCE(obj_description(a.attrelid, 'pg_class'), '')
	FROM pg_attribute a
	JOIN pg_type d ON d.oid = a.atttypid
	JOIN pg_type t ON t.oid = CASE WHEN d.typtype = 'd' THEN d.typbasetype ELSE d.oid END
	LEFT JOIN pg_type e ON t.typcategory = 'A' AND e.oid = t.typelem
	WHERE a.attrelid = to_regclass($1) AND a.attnum > 0 AND NOT a.attisdropped
	ORDER BY a.attnum`

func postgresTableColumns(ctx context.Context, tx *sql.Tx, table string) ([]column, string, error) {
	rows, err := tx.QueryContext(ctx, postgresColumns, table)
	if err != nil {
		return nil, "", fmt.Errorf("read columns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var columns []column
	var tableComment string
	for rows.Next() {
		var c column
		var values string
		var size int
		if err := rows.Scan(&c.name, &c.typ, &c.array, &c.nullable, &c.maxLength, &size, &values, &c.comment, &tableComment); err != nil {
			return nil, "", fmt.Errorf("read columns: %w", err)
		}
		// The type modifier of a numeric has its digits in the upper half and its scale in the lower.
		if digits, scale := size>>16, size&0x7ff; digits >= scale {
			c.whole, c.decimals = digits-scale, scale
		}
		if values != "" {
			c.values = strings.Split(values, "\x01")
		}
		columns = append(columns, c)
	}
	return columns, tableComment, rows.Err()
}

// queryColumns runs the query and reads what the driver says about its columns, without reading
// rows. Drivers say less than the catalog: no sizes, enum values or TINYINT(1).
func queryColumns(ctx context.Context, stop context.CancelFunc, tx *sql.Tx, req DescribeRequest) ([]column, error) {
	rows, err := tx.QueryContext(ctx, req.SQL, req.Args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		stop() // so that closing does not read the whole result
		_ = rows.Close()
	}()
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	columns := make([]column, len(types))
	for i, t := range types {
		name := strings.ToLower(t.DatabaseTypeName())
		c := column{name: t.Name(), nullable: true}
		c.typ, c.unsigned = strings.CutPrefix(name, "unsigned ")
		c.typ, c.array = strings.CutPrefix(c.typ, "_")
		if nullable, known := t.Nullable(); known {
			c.nullable = nullable
		}
		columns[i] = c
	}
	return columns, nil
}

// rowSchema describes a row. Every column is required, since a row always has them all, and a name
// with dots makes nested objects, as when rows are mapped to a model.
func rowSchema(columns []column) (*jsonschema.Schema, error) {
	root := &jsonschema.Schema{Type: jsonObject, Properties: map[string]*jsonschema.Schema{}}
	made := map[*jsonschema.Schema]struct{}{root: {}}
	for _, c := range columns {
		parts := strings.Split(c.name, ".")
		at := root
		for _, part := range parts[:len(parts)-1] {
			next, exists := at.Properties[part]
			if !exists {
				next = &jsonschema.Schema{Type: jsonObject, Properties: map[string]*jsonschema.Schema{}}
				made[next] = struct{}{}
				addProperty(at, part, next)
			}
			if _, ok := made[next]; !ok {
				return nil, fmt.Errorf("%w: %q is both a value and an object", ErrColumnNames, part)
			}
			at = next
		}
		last := parts[len(parts)-1]
		if last == "" {
			return nil, fmt.Errorf("%w: a column has no name, give it an alias", ErrColumnNames)
		}
		if _, exists := at.Properties[last]; exists {
			return nil, fmt.Errorf("%w: %q appears twice, give one an alias", ErrColumnNames, c.name)
		}
		addProperty(at, last, columnSchema(c))
	}
	return root, nil
}

func addProperty(object *jsonschema.Schema, name string, property *jsonschema.Schema) {
	object.Properties[name] = property
	object.PropertyOrder = append(object.PropertyOrder, name)
	object.Required = append(object.Required, name)
}

func columnSchema(c column) *jsonschema.Schema {
	s := valueSchema(c)
	if c.array {
		// An array in Postgres can hold nulls whatever its column says.
		allowNull(s)
		s = &jsonschema.Schema{Type: jsonArray, Items: s}
	}
	if c.nullable {
		allowNull(s)
	}
	s.Description = c.comment
	return s
}

func allowNull(s *jsonschema.Schema) {
	if s.Type != "" {
		s.Types, s.Type = []string{s.Type}, ""
	}
	s.Types = append(s.Types, jsonNull)
	if s.Enum != nil {
		s.Enum = append(s.Enum, nil)
	}
}

func decimalPattern(c column) string {
	if c.whole+c.decimals == 0 {
		return datamodel.AnyDecimal
	}
	return datamodel.DecimalPattern(c.whole, c.decimals)
}

// valueSchema maps a column type of either database. A type that is not listed, such as an interval
// or an address, arrives as text.
func valueSchema(c column) *jsonschema.Schema {
	if c.flag {
		return &jsonschema.Schema{Type: jsonBoolean}
	}
	if len(c.values) > 0 {
		s := &jsonschema.Schema{Type: jsonString}
		for _, v := range c.values {
			s.Enum = append(s.Enum, v)
		}
		return s
	}
	switch c.typ {
	case "bool", "boolean":
		return &jsonschema.Schema{Type: jsonBoolean}
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "year", "int2", "int4", "int8":
		s := &jsonschema.Schema{Type: jsonInteger}
		if c.unsigned {
			s.Minimum = new(float64)
		}
		return s
	case "float", "double", "float4", "float8":
		return &jsonschema.Schema{Type: jsonNumber}
	case kindDecimal, "numeric":
		return &jsonschema.Schema{Type: jsonString, Pattern: decimalPattern(c)}
	case formatDate:
		return &jsonschema.Schema{Type: jsonString, Format: formatDate}
	case "datetime", "timestamp", "timestamptz":
		return &jsonschema.Schema{Type: jsonString, Format: formatDateTime}
	case formatUUID:
		return &jsonschema.Schema{Type: jsonString, Format: formatUUID}
	case "json", "jsonb":
		return &jsonschema.Schema{Types: []string{jsonObject, jsonArray}}
	}
	s := &jsonschema.Schema{Type: jsonString}
	if c.maxLength > 0 {
		s.MaxLength = &c.maxLength
	}
	return s
}

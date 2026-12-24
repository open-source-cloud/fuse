package sql

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

const (
	generatedID    = "id"
	positionColumn = "position"

	// maxNameLength is the shorter limit of the two databases, Postgres'.
	maxNameLength = 63
	// maxVarchar is the longest text kept as VARCHAR. Longer or unlimited text has its own type.
	maxVarchar = 1000
	// maxMySQLKey is how many characters of four bytes fit in a MySQL index.
	maxMySQLKey = 768
	// MySQL needs a size for exact numbers. These are for a model that allows any.
	anyWhole    = 28
	anyDecimals = 10
)

var (
	// ErrBadTable is returned for a table name that would need quotes
	ErrBadTable = errors.New("table must be a name, or schema.name, of letters, digits and _")
	// ErrBadKey is returned when the key cannot identify a row
	ErrBadKey = errors.New("key must list the fields of the data model that identify a row")

	tableName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	columnName = regexp.MustCompile(`^[\p{L}\p{N}_ \-]+$`)
)

// tableColumn is one column of a table made from a data model.
type tableColumn struct {
	name  string
	field datamodel.Field
}

// childTable holds a list of the model: one row for each item, with the row it belongs to.
type childTable struct {
	list    datamodel.List
	name    string
	columns []tableColumn
}

// layout says how the objects of a data model are kept in tables. Every table has an id. Fields of
// nested objects are columns such as address_city, and each list is a table of its own.
type layout struct {
	mysql   bool
	schema  string
	name    string
	table   *datamodel.Table
	columns []tableColumn
	// key are the indexes of the columns that identify a row.
	key      []int
	children []childTable
	// ownID is true when the key is the model's own number called id, which is then the table's id.
	ownID bool
}

func newLayout(mysqlDriver bool, table string, model *datamodel.Compiled, key []string) (*layout, error) {
	l := &layout{mysql: mysqlDriver, name: table}
	if before, after, ok := strings.Cut(table, "."); ok {
		l.schema, l.name = before, after
	}
	if (l.schema != "" && !tableName.MatchString(l.schema)) || !tableName.MatchString(l.name) || len(l.name) > maxNameLength {
		return nil, fmt.Errorf("%w: %q", ErrBadTable, table)
	}
	var err error
	if l.table, err = model.Table(); err != nil {
		return nil, err
	}
	if err := l.findKey(key); err != nil {
		return nil, err
	}
	reserved := []string{generatedID}
	if l.ownID {
		reserved = nil
	}
	if l.columns, err = nameColumns(l.table.Fields, reserved); err != nil {
		return nil, err
	}
	for _, list := range l.table.Lists {
		child := childTable{list: list, name: l.name + "_" + strings.Join(list.Path, "_")}
		if !tableName.MatchString(child.name) || len(child.name) > maxNameLength {
			return nil, fmt.Errorf("%w: the list %s would be the table %q", ErrBadTable, list.Name(), child.name)
		}
		if child.columns, err = nameColumns(list.Fields, []string{generatedID, l.parentColumn(), positionColumn}); err != nil {
			return nil, fmt.Errorf("%s: %w", list.Name(), err)
		}
		l.children = append(l.children, child)
	}
	return l, nil
}

func (l *layout) findKey(key []string) error {
	if len(key) == 0 {
		return ErrBadKey
	}
	length := 0
	for _, name := range key {
		i := slices.IndexFunc(l.table.Fields, func(f datamodel.Field) bool { return f.Name() == name })
		if i < 0 || slices.Contains(l.key, i) {
			return fmt.Errorf("%w: %q is not one of them, or is there twice", ErrBadKey, name)
		}
		field := l.table.Fields[i]
		if field.Nullable {
			return fmt.Errorf("%w: %s must be required in the data model and not accept null", ErrBadKey, name)
		}
		if _, _, decimal := field.Decimal(); field.Type == jsonString && field.Format == "" && !decimal {
			if field.MaxLength == 0 {
				return fmt.Errorf("%w: %s needs a maxLength in the data model", ErrBadKey, name)
			}
			length += field.MaxLength
		}
		l.key = append(l.key, i)
	}
	if length > maxMySQLKey {
		return fmt.Errorf("%w: together they have up to %d characters, and an index holds %d", ErrBadKey, length, maxMySQLKey)
	}
	only := l.table.Fields[l.key[0]]
	l.ownID = len(l.key) == 1 && only.Name() == generatedID && only.Type == jsonInteger
	return nil
}

// nameColumns names the columns of fields. A field that has the name of a column the table adds by
// itself gets a _ at its end.
func nameColumns(fields []datamodel.Field, reserved []string) ([]tableColumn, error) {
	columns := make([]tableColumn, len(fields))
	taken := map[string]string{}
	for i, f := range fields {
		name := strings.ReplaceAll(strings.Join(f.Path, "_"), ".", "_")
		if len(f.Path) == 0 {
			name = "value"
		}
		if slices.ContainsFunc(reserved, func(r string) bool { return strings.EqualFold(r, name) }) {
			name += "_"
		}
		if !columnName.MatchString(name) || len(name) > maxNameLength {
			return nil, fmt.Errorf("%w: %s cannot name a column", ErrColumnNames, f.Name())
		}
		if other, twice := taken[strings.ToLower(name)]; twice {
			return nil, fmt.Errorf("%w: %s and %s would both be the column %s", ErrColumnNames, other, f.Name(), name)
		}
		taken[strings.ToLower(name)] = f.Name()
		columns[i] = tableColumn{name: name, field: f}
	}
	return columns, nil
}

func (l *layout) parentColumn() string {
	return l.name + "_id"
}

func (l *layout) quote(name string) string {
	if l.mysql {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (l *layout) quoteAll(columns []tableColumn) []string {
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = l.quote(c.name)
	}
	return names
}

// path is a table's full name, quoted.
func (l *layout) path(table string) string {
	if l.schema == "" {
		return l.quote(table)
	}
	return l.quote(l.schema) + "." + l.quote(table)
}

func (l *layout) keyColumns() []tableColumn {
	columns := make([]tableColumn, len(l.key))
	for i, at := range l.key {
		columns[i] = l.columns[at]
	}
	return columns
}

// create returns the statement that makes the main table.
func (l *layout) create() string {
	var parts []string
	if !l.ownID {
		parts = append(parts, l.idColumn())
	}
	for i, c := range l.columns {
		parts = append(parts, l.definition(c, slices.Contains(l.key, i)))
	}
	constraint := "UNIQUE"
	if l.ownID {
		constraint = "PRIMARY KEY"
	}
	parts = append(parts, constraint+" ("+strings.Join(l.quoteAll(l.keyColumns()), ", ")+")")
	return l.createTable(l.name, parts)
}

// createChild returns the statement that makes the table of a list.
func (l *layout) createChild(child childTable) string {
	parent := l.quote(l.parentColumn())
	parts := make([]string, 0, len(child.columns)+5)
	parts = append(parts, l.idColumn(), parent+" BIGINT NOT NULL", l.quote(positionColumn)+" INT NOT NULL")
	for _, c := range child.columns {
		parts = append(parts, l.definition(c, false))
	}
	parts = append(parts,
		"UNIQUE ("+parent+", "+l.quote(positionColumn)+")",
		"FOREIGN KEY ("+parent+") REFERENCES "+l.path(l.name)+" ("+l.quote(generatedID)+") ON DELETE CASCADE")
	return l.createTable(child.name, parts)
}

func (l *layout) createTable(name string, parts []string) string {
	statement := "CREATE TABLE IF NOT EXISTS " + l.path(name) + " (\n  " + strings.Join(parts, ",\n  ") + "\n)"
	if l.mysql {
		statement += " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"
	}
	return statement
}

// addColumn returns the statement that adds a column to a table that has rows, so it accepts null.
func (l *layout) addColumn(table string, c tableColumn) string {
	c.field.Nullable = true
	return "ALTER TABLE " + l.path(table) + " ADD COLUMN " + l.definition(c, false)
}

func (l *layout) idColumn() string {
	if l.mysql {
		return l.quote(generatedID) + " BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY"
	}
	return l.quote(generatedID) + " BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY"
}

func (l *layout) definition(c tableColumn, key bool) string {
	typ := l.columnType(c.field)
	if l.mysql && key && strings.HasPrefix(typ, "VARCHAR") {
		// The usual collations read "cafe" and "Café" as one key.
		typ += " CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"
	}
	if !c.field.Nullable {
		return l.quote(c.name) + " " + typ + " NOT NULL"
	}
	return l.quote(c.name) + " " + typ + " NULL"
}

func (l *layout) columnType(f datamodel.Field) string {
	pick := func(mysqlType, postgresType string) string {
		if l.mysql {
			return mysqlType
		}
		return postgresType
	}
	switch f.Type {
	case jsonInteger:
		return "BIGINT"
	case jsonNumber:
		return pick("DOUBLE", "DOUBLE PRECISION")
	case jsonBoolean:
		return pick("TINYINT(1)", "BOOLEAN")
	}
	switch f.Format {
	case formatDate:
		return "DATE"
	case formatDateTime:
		return pick("DATETIME(6)", "TIMESTAMPTZ")
	case formatUUID:
		return pick("CHAR(36)", "UUID")
	}
	if whole, decimals, ok := f.Decimal(); ok {
		if whole == 0 {
			return pick(decimalType(anyWhole, anyDecimals), "NUMERIC")
		}
		return decimalType(whole, decimals)
	}
	if f.MaxLength > 0 && f.MaxLength <= maxVarchar {
		return "VARCHAR(" + strconv.Itoa(f.MaxLength) + ")"
	}
	return pick("LONGTEXT", "TEXT")
}

func decimalType(whole, decimals int) string {
	return fmt.Sprintf("DECIMAL(%d,%d)", whole+decimals, decimals)
}

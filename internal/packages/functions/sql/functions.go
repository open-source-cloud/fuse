package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultLimit          = 1000
	defaultTimeoutSeconds = 30
	// maxLimit caps the rows one query returns, since they are all held in memory.
	maxLimit = 100_000
	// maxTimeoutSeconds caps how long one statement may hold a connection and a node.
	maxTimeoutSeconds = 300
)

var (
	// ErrSQLRequired is returned when the sql input is missing
	ErrSQLRequired = errors.New("sql is required")
	// ErrReadOnly is returned when sql/exec runs with readOnly set
	ErrReadOnly = errors.New("this connection is read-only: sql/exec is not allowed")
	// ErrNotAQuery is returned when sql/query gets a statement that does not read
	ErrNotAQuery = errors.New("sql/query only runs SELECT, WITH, SHOW, EXPLAIN, DESCRIBE, VALUES or TABLE; use sql/exec to change data")
	// ErrIntoFile is returned when sql/query writes a file with SELECT ... INTO OUTFILE or DUMPFILE
	ErrIntoFile = errors.New("sql/query refuses any statement that contains OUTFILE or DUMPFILE, " +
		"even in a string or comment, since INTO OUTFILE and INTO DUMPFILE write files on the server")
	// ErrBadLimit is returned when limit is above the maximum
	ErrBadLimit = fmt.Errorf("limit must be at most %d", maxLimit)
	// ErrBadTimeout is returned when timeout is negative or above the maximum
	ErrBadTimeout = fmt.Errorf("timeout must be between 1 and %d seconds", maxTimeoutSeconds)
	// ErrBadArgs is returned when args is not a list
	ErrBadArgs = errors.New("args must be a list of values bound in order ($1, $2 on postgres, ? on mysql)")
)

func param(name, typ string, required bool, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Required: required, Description: description, Default: def}
}

func commonParams() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		param("driver", "string", false, "Database engine: postgres (default) or mysql", DriverPostgres).OneOf(DriverPostgres, DriverMySQL),
		param("dsn", "string", true, "Connection string. Map it from a credential, never type it in the schema", nil),
		param("sql", "string", true, "SQL with placeholders: $1, $2 on postgres, ? on mysql", nil),
		param("args", "[]any", false, "Values bound to the placeholders, in order", nil),
		param("timeout", "int", false, "Timeout in seconds", defaultTimeoutSeconds),
	}
}

func metadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

func queryMetadata() workflow.FunctionMetadata {
	params := append(commonParams(),
		param("limit", "int", false, "Maximum rows returned (default 1000). With output file: default every row", nil),
		param("output", "string", false, "values (default) returns the rows. file writes them to a file and returns rowsFile, for sets of rows too large to pass between nodes", "values").OneOf("values", "file"),
		param("file", "string", false, "With output file: key to keep the file under. Default: a temporary file, deleted with the execution", nil),
		param("dataModel", "string", false, "Data model each row becomes, e.g. customer or customer@2. Name columns after its fields, with dots for nested ones: city AS \"address.city\"", nil))
	return metadata(params, []workflow.ParameterSchema{
		param("rows", "[]map", false, "Rows as objects keyed by column name. Not set with output file", nil),
		param("rowsFile", "map", false, "With output file: the reference to the rows, for the next node", nil),
		param("columns", "[]string", false, "Column names in result order", nil),
		param("count", "int", false, "Number of rows returned", nil),
		param("truncated", "bool", false, "True when the query had more rows than limit", nil),
	})
}

func execMetadata() workflow.FunctionMetadata {
	params := append(commonParams(),
		param("readOnly", "bool", false, "Refuse to run. Map it from the credential to make a connection read-only", false))
	return metadata(params, []workflow.ParameterSchema{
		param("rowsAffected", "int", false, "Rows changed by the statement", nil),
		param("lastInsertId", "int", false, "Last inserted id, on mysql", nil),
	})
}

// request is the parsed input shared by query and exec
type request struct {
	driver  string
	db      *sql.DB
	sql     string
	args    []any
	timeout time.Duration
}

func (p *Pools) request(input *workflow.FunctionInput) (request, error) {
	r := request{sql: strings.TrimSpace(input.GetStr("sql"))}
	if r.sql == "" {
		return r, ErrSQLRequired
	}
	switch args := input.Get("args").(type) {
	case nil:
	case []any:
		r.args = args
	default:
		return r, ErrBadArgs
	}
	c, err := p.connection(input)
	r.driver, r.db, r.timeout = c.driver, c.db, c.timeout
	return r, err
}

// connection reads the inputs every function has: the database and the timeout.
func (p *Pools) connection(input *workflow.FunctionInput) (request, error) {
	var r request
	secs := input.GetInt("timeout")
	if secs == 0 {
		secs = defaultTimeoutSeconds
	}
	if secs < 0 || secs > maxTimeoutSeconds {
		return r, ErrBadTimeout
	}
	r.timeout = time.Duration(secs) * time.Second
	r.driver = input.GetStr("driver")
	db, err := p.get(r.driver, input.GetStr("dsn"))
	r.db = db
	return r, err
}

func boolInput(input *workflow.FunctionInput, key string) bool {
	switch v := input.Get(key).(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(v)
		return b
	}
	return false
}

// readKeywords are the statements sql/query accepts. MySQL commits DDL even inside a read-only
// transaction, so the keyword check comes first and the transaction stops writes hidden in a
// query (a CTE with DELETE, a function with side effects).
var readKeywords = map[string]struct{}{
	"select": {}, "with": {}, "show": {}, "explain": {}, "describe": {}, "desc": {}, "values": {}, "table": {},
}

func isReadStatement(query string) bool {
	query = strings.TrimLeft(query, " \t\r\n(")
	end := strings.IndexFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r)
	})
	if end < 0 {
		end = len(query)
	}
	_, ok := readKeywords[strings.ToLower(query[:end])]
	return ok
}

// writesFile reports whether a statement could write a server file with MySQL INTO OUTFILE or
// INTO DUMPFILE. It fails closed: any occurrence of either word, in any case and even inside a
// string, a quoted identifier or a comment, refuses the query. Parsing MySQL quoting and
// comments exactly depends on sql_mode and the server flavor (MariaDB /*M! */, "--" without a
// space, backslashes in backticks), so a lexer here could be fooled; a plain search cannot.
func writesFile(query string) bool {
	lower := strings.ToLower(query)
	return strings.Contains(lower, "outfile") || strings.Contains(lower, "dumpfile")
}

// query runs only read statements, in a read-only transaction, so the database refuses any
// table write. A read-only transaction still lets a statement read server files or take
// locks when the user has the privilege, so the docs ask for a least-privilege user; and
// sql/query is not an agent tool, since it takes the DSN as input.
func (p *functions) query(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	req, err := p.request(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := checkQuery(req.sql); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	model, err := p.model(input.GetStr("dataModel"))
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	toFile, err := rowfile.Wanted(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	limit := input.GetInt("limit")
	if limit > maxLimit && !toFile {
		return workflow.NewFunctionResultError(ErrBadLimit)
	}
	if limit <= 0 && !toFile {
		limit = defaultLimit
	}

	ctx, cancel := context.WithTimeout(context.Background(), req.timeout)
	defer cancel()
	tx, err := beginRead(ctx, req.db, req.driver, req.timeout)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, req.sql, req.args...)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = rows.Close() }()

	var output map[string]any
	if toFile {
		output, err = p.writeRows(ctx, execInfo, rows, limit, model)
	} else {
		output, err = scanRows(rows, limit, model)
	}
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if output["truncated"] == true {
		// Stop the server from streaming the rows past limit; closing rows would read them all.
		cancel()
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

func (p *functions) exec(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	if boolInput(input, "readOnly") {
		return workflow.NewFunctionResultError(ErrReadOnly)
	}
	req, err := p.request(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), req.timeout)
	defer cancel()
	res, err := execOne(ctx, req)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	affected, _ := res.RowsAffected()
	output := map[string]any{"rowsAffected": affected, "lastInsertId": int64(0)}
	if id, idErr := res.LastInsertId(); idErr == nil {
		output["lastInsertId"] = id
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

// execOne runs exactly one statement. The Postgres driver sends a statement without args in a way
// that accepts several, unless it was prepared; the MySQL one never accepts several.
func execOne(ctx context.Context, req request) (sql.Result, error) {
	if isMySQL(req.driver) {
		return req.db.ExecContext(ctx, req.sql, req.args...)
	}
	stmt, err := req.db.PrepareContext(ctx, req.sql)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stmt.Close() }()
	return stmt.ExecContext(ctx, req.args...)
}

// scanRows reads up to limit rows. With a model, each row becomes the object the model describes.
func scanRows(rows *sql.Rows, limit int, model *datamodel.Compiled) (map[string]any, error) {
	out := make([]any, 0)
	columns, truncated, err := eachRow(rows, limit, model, func(row map[string]any) error {
		out = append(out, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"rows": out, "columns": columns, "count": len(out), "truncated": truncated}, nil
}

// writeRows saves the rows to a file and returns a reference to it, so they are never all in
// memory. Without a limit it reads every row.
func (p *functions) writeRows(ctx context.Context, execInfo *workflow.ExecutionInfo, rows *sql.Rows, limit int, model *datamodel.Compiled) (map[string]any, error) {
	if limit <= 0 {
		limit = math.MaxInt
	}
	modelRef := ""
	if model != nil {
		modelRef = fmt.Sprintf("%s@%d", model.Model.ID, model.Model.Version)
	}
	var columns []string
	var truncated bool
	ref, err := rowfile.Write(ctx, p.files, rowfile.Key(execInfo, execInfo.Input.GetStr("file")), modelRef, func(add func(any) error) error {
		var err error
		columns, truncated, err = eachRow(rows, limit, model, func(row map[string]any) error { return add(row) })
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"rowsFile": ref.Output(), "columns": columns, "count": ref.Count, "truncated": truncated}, nil
}

// eachRow calls each with up to limit rows and reports whether there were more.
func eachRow(rows *sql.Rows, limit int, model *datamodel.Compiled, each func(map[string]any) error) ([]string, bool, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, false, err
	}
	var arrays map[int]struct{}
	if model != nil {
		if arrays, err = mappableColumns(rows, columns); err != nil {
			return nil, false, err
		}
	}
	for count := 0; rows.Next(); count++ {
		if count >= limit {
			return columns, true, nil
		}
		row, err := scanRow(rows, columns, arrays)
		if err != nil {
			return nil, false, err
		}
		if model != nil {
			if row, err = model.Shape(row); err != nil {
				return nil, false, fmt.Errorf("row %d does not fit the data model %s: %w", count+1, model.Model.ID, err)
			}
		}
		if err := each(row); err != nil {
			return nil, false, err
		}
	}
	return columns, false, rows.Err()
}

func scanRow(rows *sql.Rows, columns []string, arrays map[int]struct{}) (map[string]any, error) {
	values := make([]any, len(columns))
	ptrs := make([]any, len(columns))
	for i := range values {
		ptrs[i] = &values[i]
		if _, ok := arrays[i]; ok {
			ptrs[i] = &arrayColumn{into: &values[i]}
		}
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	row := make(map[string]any, len(columns))
	for i, name := range columns {
		row[name] = plainValue(values[i])
	}
	return row, nil
}

// plainValue turns driver values into JSON friendly ones: text instead of bytes, RFC 3339 for
// times.
func plainValue(v any) any {
	switch value := v.(type) {
	case []byte:
		return string(value)
	case time.Time:
		return value.Format(time.RFC3339Nano)
	default:
		return value
	}
}

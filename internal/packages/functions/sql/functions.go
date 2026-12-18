package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultLimit          = 1000
	defaultTimeoutSeconds = 30
)

var (
	// ErrSQLRequired is returned when the sql input is missing
	ErrSQLRequired = errors.New("sql is required")
	// ErrReadOnly is returned when sql/exec runs with readOnly set
	ErrReadOnly = errors.New("this connection is read-only: sql/exec is not allowed")
	// ErrNotAQuery is returned when sql/query gets a statement that does not read
	ErrNotAQuery = errors.New("sql/query only runs SELECT, WITH, SHOW, EXPLAIN, DESCRIBE, VALUES or TABLE; use sql/exec to change data")
	// ErrBadArgs is returned when args is not a list
	ErrBadArgs = errors.New("args must be a list of values bound in order ($1, $2 on postgres, ? on mysql)")
)

func param(name, typ string, required bool, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Required: required, Description: description, Default: def}
}

func commonParams() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		param("driver", "string", false, "Database engine: postgres (default) or mysql", DriverPostgres),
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
		param("limit", "int", false, "Maximum rows returned (default 1000)", defaultLimit))
	return metadata(params, []workflow.ParameterSchema{
		param("rows", "[]map", false, "Rows as objects keyed by column name", nil),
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
	r.timeout = time.Duration(input.GetInt("timeout")) * time.Second
	if r.timeout <= 0 {
		r.timeout = defaultTimeoutSeconds * time.Second
	}
	db, err := p.get(input.GetStr("driver"), input.GetStr("dsn"))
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

// query runs only read statements, in a read-only transaction, so the database refuses any
// write. This keeps sql/query safe to hand to an agent as a tool.
func (p *Pools) query(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	req, err := p.request(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if !isReadStatement(req.sql) {
		return workflow.NewFunctionResultError(ErrNotAQuery)
	}
	limit := input.GetInt("limit")
	if limit <= 0 {
		limit = defaultLimit
	}

	ctx, cancel := context.WithTimeout(context.Background(), req.timeout)
	defer cancel()
	tx, err := req.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return workflow.NewFunctionResultError(fmt.Errorf("connect: %w", err))
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, req.sql, req.args...)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = rows.Close() }()

	output, err := scanRows(rows, limit)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if output["truncated"] == true {
		// Stop the server from streaming the rows past limit; closing rows would read them all.
		cancel()
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

func (p *Pools) exec(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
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
	res, err := req.db.ExecContext(ctx, req.sql, req.args...)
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

func scanRows(rows *sql.Rows, limit int) (map[string]any, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]any, 0)
	truncated := false
	for rows.Next() {
		if len(out) >= limit {
			truncated = true
			break
		}
		values := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, name := range columns {
			row[name] = plainValue(values[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"rows": out, "columns": columns, "count": len(out), "truncated": truncated}, nil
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

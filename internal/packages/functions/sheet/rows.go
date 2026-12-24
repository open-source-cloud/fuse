package sheet

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultLimit = 10000
	timeout      = 2 * time.Minute
	// maxColumns is the widest row a read accepts, after trailing empty cells are dropped.
	maxColumns = 1000
	// maxCells caps the cells a read keeps in node output. Each row counts at least one cell, so
	// a file of empty rows also stops.
	maxCells = 1_000_000
)

var (
	// ErrRowsRequired is returned when a write has no rows input
	ErrRowsRequired = errors.New("rows is required: a list of objects or a list of lists")
	// ErrBadRow is returned when a row is neither an object nor a list
	ErrBadRow = errors.New("each row must be an object or a list")
	// ErrTooManyColumns is returned when a row read has more than maxColumns cells
	ErrTooManyColumns = fmt.Errorf("a row has more than %d columns", maxColumns)
)

func newContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), timeout)
}

func metadata(params []workflow.ParameterSchema, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

func param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

var (
	fileParam    = param("file", "string", "Object store key of the file, relative to files/ (e.g. imports/clients.csv)", nil)
	headerParam  = param("header", "bool", "First row holds the column names. Rows are objects when true, lists when false", true)
	limitParam   = param("limit", "int", "Maximum rows to read (default 10000)", defaultLimit)
	rowsParam    = workflow.ParameterSchema{Name: "rows", Type: "[]any", Required: true, Description: "Rows to write: objects (keys are columns) or lists of cells"}
	columnsParam = param("columns", "[]string", "Column order for object rows. Default: every key, sorted", nil)
	readOutput   = []workflow.ParameterSchema{
		param("rows", "[]any", "Rows read: objects keyed by column when header is true, lists otherwise", nil),
		param("columns", "[]string", "Column names from the header row", nil),
		param("count", "int", "Number of rows returned", nil),
		param("truncated", "bool", "True when the file has more rows than limit, or more than 1,000,000 cells", nil),
	}
)

func boolInput(input *workflow.FunctionInput, key string, def bool) bool {
	switch v := input.Get(key).(type) {
	case bool:
		return v
	case string:
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func limitInput(input *workflow.FunctionInput) int {
	if n := input.GetInt("limit"); n > 0 {
		return n
	}
	return defaultLimit
}

func stringsInput(input *workflow.FunctionInput, key string) []string {
	if v, ok := input.Get(key).([]string); ok {
		return v
	}
	items := input.GetAnySliceOrDefault(key, nil)
	if items == nil {
		return nil
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = fmt.Sprint(item)
	}
	return out
}

// headerNames turns a header row into unique, non empty column names.
func headerNames(row []string) []string {
	names := make([]string, len(row))
	seen := make(map[string]int, len(row))
	for i, cell := range row {
		name := strings.TrimSpace(cell)
		if name == "" {
			name = fmt.Sprintf("column_%d", i+1)
		}
		if n := seen[name]; n > 0 {
			seen[name] = n + 1
			name = fmt.Sprintf("%s_%d", name, n+1)
		} else {
			seen[name] = 1
		}
		names[i] = name
	}
	return names
}

// rowCollector builds the output of a read, one record at a time, so large files stop at limit
// rows or maxCells cells, whichever comes first.
type rowCollector struct {
	header   bool
	limit    int
	maxCells int
	// keep takes each row instead of rows, when it is set
	keep      func(row any) error
	count     int
	columns   []string
	rows      []any
	cells     int
	truncated bool
}

// trimRow drops the empty cells at the end of a record.
func trimRow(record []string) []string {
	n := len(record)
	for n > 0 && record[n-1] == "" {
		n--
	}
	return record[:n]
}

// add takes the next record and reports whether more records are wanted. Empty cells at the end
// of a record are dropped, and object rows leave out empty values.
func (c *rowCollector) add(record []string) (bool, error) {
	record = trimRow(record)
	if c.header && c.columns == nil {
		if len(record) > maxColumns {
			return false, ErrTooManyColumns
		}
		c.columns = headerNames(record)
		return true, nil
	}
	if c.count >= c.limit {
		c.truncated = true
		return false, nil
	}
	if !c.header {
		if len(record) > maxColumns {
			return false, ErrTooManyColumns
		}
		if !c.spend(len(record)) {
			return false, nil
		}
		row := make([]any, len(record))
		for i, cell := range record {
			row[i] = cell
		}
		return true, c.take(row)
	}
	width := min(len(record), len(c.columns))
	filled := 0
	for _, cell := range record[:width] {
		if cell != "" {
			filled++
		}
	}
	if !c.spend(filled) {
		return false, nil
	}
	row := make(map[string]any, filled)
	for i, cell := range record[:width] {
		if cell != "" {
			row[c.columns[i]] = cell
		}
	}
	return true, c.take(row)
}

// spend takes n cells (at least one) from the budget, or marks the read truncated.
func (c *rowCollector) spend(n int) bool {
	n = max(n, 1)
	if c.cells+n > c.maxCells {
		c.truncated = true
		return false
	}
	c.cells += n
	return true
}

func (c *rowCollector) take(row any) error {
	c.count++
	if c.keep != nil {
		return c.keep(row)
	}
	c.rows = append(c.rows, row)
	return nil
}

func (c *rowCollector) output() map[string]any {
	rows := c.rows
	if rows == nil {
		rows = []any{}
	}
	columns := c.columns
	if columns == nil {
		columns = []string{}
	}
	return map[string]any{"rows": rows, "columns": columns, "count": c.count, "truncated": c.truncated}
}

// tableFrom turns the rows input into cells, with the header row first when header is true and
// the columns are known. It also returns the number of data rows.
// fallbackColumns orders object rows when the columns input is empty (the header of the sheet
// being appended to).
func tableFrom(input *workflow.FunctionInput, header bool, fallbackColumns []string) ([][]any, int, error) {
	rows, ok := input.Get("rows").([]any)
	if !ok {
		if input.Get("rows") == nil {
			return nil, 0, ErrRowsRequired
		}
		return nil, 0, ErrBadRow
	}
	columns := columnNames(input, rows, fallbackColumns)

	table := make([][]any, 0, len(rows)+1)
	if header && len(columns) > 0 {
		headerRow := make([]any, len(columns))
		for i, c := range columns {
			headerRow[i] = c
		}
		table = append(table, headerRow)
	}
	for _, r := range rows {
		switch row := r.(type) {
		case map[string]any:
			cells := make([]any, len(columns))
			for i, c := range columns {
				cells[i] = row[c]
			}
			table = append(table, cells)
		case []any:
			table = append(table, row)
		case []string:
			cells := make([]any, len(row))
			for i, v := range row {
				cells[i] = v
			}
			table = append(table, cells)
		default:
			return nil, 0, ErrBadRow
		}
	}
	return table, len(rows), nil
}

// columnNames returns the columns input, or fallback, or the keys of the object rows.
func columnNames(input *workflow.FunctionInput, rows []any, fallback []string) []string {
	if columns := stringsInput(input, "columns"); columns != nil {
		return columns
	}
	if fallback != nil {
		return fallback
	}
	return objectKeys(rows)
}

func objectKeys(rows []any) []string {
	set := map[string]struct{}{}
	for _, r := range rows {
		if row, ok := r.(map[string]any); ok {
			for k := range row {
				set[k] = struct{}{}
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func cellString(v any) string {
	switch c := v.(type) {
	case nil:
		return ""
	case string:
		return c
	case float64:
		return strconv.FormatFloat(c, 'f', -1, 64)
	default:
		return fmt.Sprint(c)
	}
}

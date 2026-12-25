package sheet

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/xuri/excelize/v2"
)

const defaultSheet = "Sheet1"

var (
	// ErrSheetNotFound is returned when the named sheet is not in the workbook
	ErrSheetNotFound = errors.New("sheet not found")
	// ErrBadRange is returned for a range that is not like A1:D100
	ErrBadRange = errors.New("range must look like A1:D100")
	// ErrAppendNeedsFile is returned when append is set without a file key
	ErrAppendNeedsFile = errors.New("append needs file: the workbook to append to")
)

var xlsxSourceParams = []workflow.ParameterSchema{
	fileParam,
	param("contentBase64", "string", "Inline XLSX as base64, used when file is not set", nil),
}

func xlsxSheetsMetadata() workflow.FunctionMetadata {
	return metadata(xlsxSourceParams, []workflow.ParameterSchema{
		param("sheets", "[]string", "Sheet names in workbook order", nil),
	})
}

func xlsxReadMetadata() workflow.FunctionMetadata {
	params := append([]workflow.ParameterSchema{}, xlsxSourceParams...)
	params = append(params,
		param("sheet", "string", "Sheet to read. Default: the first sheet", nil),
		param("range", "string", "Cells to read, e.g. A1:D100. The header row is the first row of the range", nil),
		headerParam,
		limitParam,
	)
	return metadata(params, readOutput)
}

func xlsxWriteMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		rowsParam,
		columnsParam,
		headerParam,
		param("sheet", "string", "Sheet to write to, created when missing (default Sheet1)", defaultSheet),
		param("file", "string", "Object store key to write to. When empty the workbook is returned inline in contentBase64", nil),
		param("append", "bool", "Append the rows after the last used row of an existing file (no header is written)", false),
		param("formats", "map[string]any", "Excel format code of columns by name, e.g. {\"total\": \"#,##0.00\", \"due\": \"dd/mm/yyyy\"}. Text such as 12.5 or 2026-12-23 becomes a number or a date", nil),
		param("style", "bool", "On a new sheet, fit the column widths, and make the header bold, always in view and with filters", true),
	}, []workflow.ParameterSchema{
		param("file", "string", "Key the workbook was written to", nil),
		param("contentBase64", "string", "The workbook as base64, when no file was given", nil),
		param("sheet", "string", "Sheet written", nil),
		param("count", "int", "Number of rows written, without the header", nil),
		param("size", "int", "Size in bytes", nil),
	})
}

func (s *sheets) openWorkbook(ctx context.Context, input *workflow.FunctionInput) (*excelize.File, error) {
	data, err := s.files.Load(ctx, input.GetStr, files.Source{Key: "file", Base64: "contentBase64"})
	if err != nil {
		return nil, err
	}
	return openXLSX(data)
}

// Zip bomb guards: excelize defaults allow 16 GB unzipped.
const (
	unzipSizeLimit    = 64 << 20
	unzipXMLSizeLimit = 16 << 20
)

func openXLSX(data []byte) (*excelize.File, error) {
	if err := preflightXLSX(data); err != nil {
		return nil, err
	}
	f, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{
		UnzipSizeLimit:    unzipSizeLimit,
		UnzipXMLSizeLimit: unzipXMLSizeLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("open xlsx: %w", err)
	}
	return f, nil
}

func (s *sheets) xlsxSheets(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	ctx, cancel := newContext()
	defer cancel()
	f, err := s.openWorkbook(ctx, execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = f.Close() }()
	return workflow.NewFunctionResultSuccessWith(map[string]any{"sheets": f.GetSheetList()}), nil
}

// cellRange is an inclusive rectangle of cells, 1-based. Zero bounds mean unbounded.
type cellRange struct {
	fromCol, fromRow, toCol, toRow int
}

func parseRange(s string) (cellRange, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return cellRange{}, nil
	}
	from, to, ok := strings.Cut(s, ":")
	if !ok {
		return cellRange{}, ErrBadRange
	}
	fc, fr, err := excelize.CellNameToCoordinates(strings.TrimSpace(from))
	if err != nil {
		return cellRange{}, ErrBadRange
	}
	tc, tr, err := excelize.CellNameToCoordinates(strings.TrimSpace(to))
	if err != nil || tc < fc || tr < fr {
		return cellRange{}, ErrBadRange
	}
	return cellRange{fromCol: fc, fromRow: fr, toCol: tc, toRow: tr}, nil
}

func (r cellRange) cut(row []string) []string {
	if r.fromCol == 0 {
		return row
	}
	out := make([]string, r.toCol-r.fromCol+1)
	for i := range out {
		if c := r.fromCol - 1 + i; c < len(row) {
			out[i] = row[c]
		}
	}
	return out
}

func (s *sheets) xlsxRead(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	rng, err := parseRange(input.GetStr("range"))
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := newContext()
	defer cancel()
	f, err := s.openWorkbook(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = f.Close() }()

	sheet, err := pickSheet(f, input.GetStr("sheet"))
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	rows, err := f.Rows(sheet)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = rows.Close() }()

	collector := &rowCollector{header: boolInput(input, "header", true), limit: limitInput(input), maxCells: maxCells}
	for rowNum := 1; rows.Next(); rowNum++ {
		if rng.fromRow > 0 && rowNum < rng.fromRow {
			continue
		}
		if rng.toRow > 0 && rowNum > rng.toRow {
			break
		}
		cells, colErr := rows.Columns()
		if colErr != nil {
			return workflow.NewFunctionResultError(colErr)
		}
		if len(trimRow(cells)) > maxColumns && (rng.fromCol == 0 || rng.toCol > maxColumns) {
			return workflow.NewFunctionResultError(fmt.Errorf("row %d: %w", rowNum, ErrTooManyColumns))
		}
		more, addErr := collector.add(rng.cut(cells))
		if addErr != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("row %d: %w", rowNum, addErr))
		}
		if !more {
			break
		}
	}
	if err := rows.Error(); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(collector.output()), nil
}

func pickSheet(f *excelize.File, name string) (string, error) {
	list := f.GetSheetList()
	if name == "" {
		if len(list) == 0 {
			return "", ErrSheetNotFound
		}
		return list[0], nil
	}
	for _, s := range list {
		if s == name {
			return s, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrSheetNotFound, name)
}

func (s *sheets) xlsxWrite(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	key := input.GetStr("file")
	appendRows := boolInput(input, "append", false)
	if appendRows && key == "" {
		return workflow.NewFunctionResultError(ErrAppendNeedsFile)
	}
	sheet := strings.TrimSpace(input.GetStr("sheet"))
	if sheet == "" {
		sheet = defaultSheet
	}

	ctx, cancel := newContext()
	defer cancel()
	f, startRow, existingHeader, err := s.workbookForWrite(ctx, key, sheet, appendRows)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	defer func() { _ = f.Close() }()

	header := boolInput(input, "header", true) && startRow == 1
	// Appended object rows follow the columns the sheet already has.
	var fallback []string
	if startRow > 1 && boolInput(input, "header", true) {
		fallback = existingHeader
	}
	table, count, err := tableFrom(input, header, fallback)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	for i, row := range table {
		cell, _ := excelize.CoordinatesToCellName(1, startRow+i)
		if err := f.SetSheetRow(sheet, cell, &row); err != nil {
			return workflow.NewFunctionResultError(err)
		}
	}
	if err := decorate(f, sheet, input, table, startRow, header, fallback); err != nil {
		return workflow.NewFunctionResultError(err)
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	output := map[string]any{"sheet": sheet, "count": count, "size": buf.Len(), "file": "", "contentBase64": ""}
	if key == "" {
		output["contentBase64"] = base64.StdEncoding.EncodeToString(buf.Bytes())
		return workflow.NewFunctionResultSuccessWith(output), nil
	}
	if output["file"], err = s.files.Put(ctx, key, buf.Bytes()); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

// decorate applies the formats and style inputs to the table just written at startRow
func decorate(
	f *excelize.File, sheet string, input *workflow.FunctionInput, table [][]any, startRow int, header bool, fallback []string,
) error {
	rows, _ := input.Get("rows").([]any)
	formats, err := formatsInput(input, columnNames(input, rows, fallback))
	if err != nil {
		return err
	}
	body, bodyRow := table, startRow
	if header && len(table) > len(rows) { // the header row was written
		body, bodyRow = table[1:], startRow+1
	}
	if err := applyFormats(f, sheet, body, bodyRow, formats); err != nil {
		return err
	}
	if startRow > 1 || len(table) == 0 || !boolInput(input, "style", true) {
		return nil
	}
	return styleSheet(f, sheet, table, len(table) > len(rows))
}

// workbookForWrite opens the existing workbook when appending (or creates a new one) and returns
// the first row to write to and the sheet's existing header row, if any.
func (s *sheets) workbookForWrite(ctx context.Context, key, sheet string, appendRows bool) (*excelize.File, int, []string, error) {
	var f *excelize.File
	if appendRows {
		exists, err := s.files.Exists(ctx, key)
		if err != nil {
			return nil, 0, nil, err
		}
		if exists {
			data, err := s.files.Get(ctx, key)
			if err != nil {
				return nil, 0, nil, err
			}
			if f, err = openXLSX(data); err != nil {
				return nil, 0, nil, err
			}
		}
	}
	if f == nil {
		f = excelize.NewFile()
		if sheet != defaultSheet {
			if _, err := f.NewSheet(sheet); err != nil {
				return nil, 0, nil, err
			}
			_ = f.DeleteSheet(defaultSheet)
		}
		return f, 1, nil, nil
	}
	if idx, _ := f.GetSheetIndex(sheet); idx < 0 {
		if _, err := f.NewSheet(sheet); err != nil {
			return nil, 0, nil, err
		}
		return f, 1, nil, nil
	}
	header, count, err := headerAndCount(f, sheet)
	if err != nil {
		return nil, 0, nil, err
	}
	return f, count + 1, header, nil
}

// headerAndCount streams a sheet and keeps only its first row, so appending to a large or very
// wide sheet does not load every cell.
func headerAndCount(f *excelize.File, sheet string) ([]string, int, error) {
	rows, err := f.Rows(sheet)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var header []string
	count := 0
	for rows.Next() {
		count++
		if count > 1 {
			continue
		}
		cells, colErr := rows.Columns()
		if colErr != nil {
			return nil, 0, colErr
		}
		header = trimRow(cells)
		if len(header) > maxColumns {
			return nil, 0, ErrTooManyColumns
		}
	}
	return header, count, rows.Error()
}

package sheet

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

var (
	// ErrBadDelimiter is returned for a delimiter that is not one character
	ErrBadDelimiter = errors.New("delimiter must be a single character, e.g. , or ; or \\t")
	// ErrBadEncoding is returned for an unknown encoding
	ErrBadEncoding = errors.New("encoding must be utf-8, latin1 or windows-1252")
	// ErrFileNeedsHeader is returned when a CSV without column names should become a file of rows
	ErrFileNeedsHeader = errors.New("output file needs a header: each row in the file is an object with the column names")
)

const (
	byteOrderMark = "\xef\xbb\xbf"
	// fileTimeout bounds a CSV that becomes a file of rows, which can have gigabytes.
	fileTimeout = 30 * time.Minute
)

var csvParams = []workflow.ParameterSchema{
	param("delimiter", "string", "Field delimiter: , (default), ; or \\t", ","),
	param("encoding", "string", "Text encoding: utf-8 (default), latin1 (ISO-8859-1) or windows-1252", "utf-8").OneOf("utf-8", "latin1", "windows-1252"),
}

func csvReadMetadata() workflow.FunctionMetadata {
	params := []workflow.ParameterSchema{
		fileParam,
		param("content", "string", "Inline CSV text, used when file is not set", nil),
		headerParam,
		param("limit", "int", "Maximum rows to read (default 10000). With output file: default every row", nil),
		param("output", "string", "values (default) returns the rows. file writes them to a file and returns rowsFile, for sets of rows too large to pass between nodes. It needs a header", "values").OneOf("values", "file"),
		param("rowsKey", "string", "With output file: key to keep the file of rows under. Default: a temporary file, deleted with the execution", nil),
	}
	output := slices.Concat(readOutput, []workflow.ParameterSchema{
		param("rowsFile", "map", "With output file: the reference to the rows, for the next node", nil),
	})
	return metadata(slices.Concat(params, csvParams), output)
}

func csvWriteMetadata() workflow.FunctionMetadata {
	params := []workflow.ParameterSchema{
		rowsParam,
		columnsParam,
		headerParam,
		param("file", "string", "Object store key to write to. When empty the CSV is returned inline in content", nil),
		param("escapeFormulas", "bool", "Prefix cells that start with = + - @ with a quote, so spreadsheet apps do not run them as formulas. Set false to write values as they are", true),
	}
	return metadata(slices.Concat(params, csvParams), []workflow.ParameterSchema{
		param("file", "string", "Key the file was written to", nil),
		param("content", "string", "The CSV text, when no file was given", nil),
		param("count", "int", "Number of rows written, without the header", nil),
		param("size", "int", "Size in bytes", nil),
	})
}

func delimiterInput(input *workflow.FunctionInput) (rune, error) {
	d := input.GetStr("delimiter")
	switch d {
	case "":
		return ',', nil
	case `\t`, "tab":
		return '\t', nil
	}
	if utf8.RuneCountInString(d) != 1 {
		return 0, ErrBadDelimiter
	}
	r, _ := utf8.DecodeRuneInString(d)
	return r, nil
}

func encodingInput(input *workflow.FunctionInput) (encoding.Encoding, error) {
	switch strings.ToLower(strings.TrimSpace(input.GetStr("encoding"))) {
	case "", "utf-8", "utf8":
		return nil, nil
	case "latin1", "latin-1", "iso-8859-1", "iso8859-1":
		return charmap.ISO8859_1, nil
	case "windows-1252", "cp1252":
		return charmap.Windows1252, nil
	}
	return nil, ErrBadEncoding
}

func (s *sheets) csvRead(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	delimiter, err := delimiterInput(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	enc, err := encodingInput(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	format := csvFormat{delimiter: delimiter, encoding: enc}
	toFile, err := rowfile.Wanted(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if toFile {
		output, fileErr := s.csvToFile(execInfo, format)
		if fileErr != nil {
			return workflow.NewFunctionResultError(fileErr)
		}
		return workflow.NewFunctionResultSuccessWith(output), nil
	}
	ctx, cancel := newContext()
	defer cancel()
	data, err := s.files.Load(ctx, input.GetStr, files.Source{Key: "file", Text: "content"})
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	collector := &rowCollector{header: boolInput(input, "header", true), limit: limitInput(input), maxCells: maxCells}
	if err := format.each(bytes.NewReader(data), collector.add); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(collector.output()), nil
}

// csvToFile turns a CSV of any size into a file of rows, holding one row at a time.
func (s *sheets) csvToFile(execInfo *workflow.ExecutionInfo, format csvFormat) (map[string]any, error) {
	input := execInfo.Input
	if !boolInput(input, "header", true) {
		return nil, ErrFileNeedsHeader
	}
	ctx, cancel := context.WithTimeout(execInfo.Context(), fileTimeout)
	defer cancel()
	source, err := s.openCSV(ctx, input)
	if err != nil {
		return nil, err
	}
	defer func() { _ = source.Close() }()

	limit := input.GetInt("limit")
	if limit <= 0 {
		limit = math.MaxInt
	}
	collector := &rowCollector{header: true, limit: limit, maxCells: math.MaxInt}
	ref, err := rowfile.Write(ctx, s.files, rowfile.Key(execInfo, input.GetStr("rowsKey")), "", func(add func(any) error) error {
		collector.keep = add
		return format.each(source, collector.add)
	})
	if err != nil {
		return nil, err
	}
	output := collector.output()
	delete(output, "rows")
	output["rowsFile"] = ref.Output()
	return output, nil
}

func (s *sheets) openCSV(ctx context.Context, input *workflow.FunctionInput) (io.ReadCloser, error) {
	if key := input.GetStr("file"); key != "" {
		return s.files.Open(ctx, key)
	}
	data, err := s.files.Load(ctx, input.GetStr, files.Source{Key: "file", Text: "content"})
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

type csvFormat struct {
	delimiter rune
	// encoding is nil for UTF-8
	encoding encoding.Encoding
}

// each passes the records of a CSV to add until it wants no more.
func (f csvFormat) each(source io.Reader, add func(record []string) (bool, error)) error {
	if f.encoding != nil {
		source = f.encoding.NewDecoder().Reader(source)
	} else {
		buffered := bufio.NewReader(source)
		if start, _ := buffered.Peek(len(byteOrderMark)); string(start) == byteOrderMark {
			_, _ = buffered.Discard(len(byteOrderMark))
		}
		source = buffered
	}
	r := csv.NewReader(source)
	r.Comma = f.delimiter
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	for {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read csv: %w", err)
		}
		if more, err := add(record); err != nil || !more {
			return err
		}
	}
}

func (s *sheets) csvWrite(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	delimiter, err := delimiterInput(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	enc, err := encodingInput(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	header := boolInput(input, "header", true)
	table, count, err := tableFrom(input, header, nil)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}

	escape := boolInput(input, "escapeFormulas", true)
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.Comma = delimiter
	for _, row := range table {
		record := make([]string, len(row))
		for i, cell := range row {
			record[i] = cellString(cell)
			if escape {
				record[i] = escapeFormula(record[i])
			}
		}
		if err := w.Write(record); err != nil {
			return workflow.NewFunctionResultError(err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	data := buf.Bytes()
	if enc != nil {
		if data, err = enc.NewEncoder().Bytes(data); err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("encode csv: %w", err))
		}
	}

	output := map[string]any{"count": count, "size": len(data), "file": "", "content": ""}
	key := input.GetStr("file")
	if key == "" {
		output["content"] = string(data)
		return workflow.NewFunctionResultSuccessWith(output), nil
	}
	ctx, cancel := newContext()
	defer cancel()
	if output["file"], err = s.files.Put(ctx, key, data); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

// escapeFormula prefixes a cell that a spreadsheet app would run as a formula (CSV injection).
func escapeFormula(cell string) string {
	if cell == "" {
		return cell
	}
	if cell[0] == '-' || cell[0] == '+' {
		if _, err := strconv.ParseFloat(cell, 64); err == nil {
			return cell // a plain number such as -2 cannot run as a formula
		}
	}
	if strings.ContainsRune("=+-@\t\r", rune(cell[0])) {
		return "'" + cell
	}
	return cell
}

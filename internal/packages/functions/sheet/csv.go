package sheet

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

var (
	// ErrBadDelimiter is returned for a delimiter that is not one character
	ErrBadDelimiter = errors.New("delimiter must be a single character, e.g. , or ; or \\t")
	// ErrBadEncoding is returned for an unknown encoding
	ErrBadEncoding = errors.New("encoding must be utf-8, latin1 or windows-1252")
)

var csvParams = []workflow.ParameterSchema{
	param("delimiter", "string", "Field delimiter: , (default), ; or \\t", ","),
	param("encoding", "string", "Text encoding: utf-8 (default), latin1 (ISO-8859-1) or windows-1252", "utf-8"),
}

func csvReadMetadata() workflow.FunctionMetadata {
	params := []workflow.ParameterSchema{
		fileParam,
		param("content", "string", "Inline CSV text, used when file is not set", nil),
		headerParam,
		limitParam,
	}
	return metadata(slices.Concat(params, csvParams), readOutput)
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
	ctx, cancel := newContext()
	defer cancel()
	data, err := s.files.Load(ctx, input.GetStr, files.Source{Key: "file", Text: "content"})
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}

	var reader io.Reader = bytes.NewReader(data)
	if enc != nil {
		reader = enc.NewDecoder().Reader(reader)
	} else {
		reader = bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	}
	r := csv.NewReader(reader)
	r.Comma = delimiter
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.ReuseRecord = false

	collector := &rowCollector{header: boolInput(input, "header", true), limit: limitInput(input)}
	for {
		record, readErr := r.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("read csv: %w", readErr))
		}
		more, addErr := collector.add(record)
		if addErr != nil {
			return workflow.NewFunctionResultError(addErr)
		}
		if !more {
			break
		}
	}
	return workflow.NewFunctionResultSuccessWith(collector.output()), nil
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

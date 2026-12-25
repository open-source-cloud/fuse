// Package rowfile passes large sets of rows between nodes as files (ADR-0090). A file holds one JSON
// object per line, compressed with gzip, and is read and written one row at a time.
package rowfile

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Format is the only format of a file of rows today
const Format = "jsonl"

// maxRowBytes caps one row, so a file with no line breaks cannot fill the memory.
const maxRowBytes = 64 << 20

var (
	// ErrBadRef is returned when an input is not a reference to a file of rows
	ErrBadRef = errors.New("not a file of rows: map the rowsFile output of the node that wrote it")
	// ErrRowTooLarge is returned for a row over maxRowBytes
	ErrRowTooLarge = fmt.Errorf("a row has more than %d MiB", maxRowBytes>>20)
	// ErrBadOutput is returned for an output that is not values or file
	ErrBadOutput = errors.New("output must be values or file")
)

// Ref names a file of rows. It is what travels between nodes in place of the rows.
type Ref struct {
	File string
	// DataModel is the fixed version the rows follow, or empty
	DataModel string
	Count     int
}

// Output returns the reference as a node output value.
func (r Ref) Output() map[string]any {
	return map[string]any{"file": r.File, "format": Format, "dataModel": r.DataModel, "count": r.Count}
}

// ParseRef reads a reference from a node input.
func ParseRef(v any) (Ref, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return Ref{}, ErrBadRef
	}
	ref := Ref{}
	ref.File, _ = m["file"].(string)
	ref.DataModel, _ = m["dataModel"].(string)
	switch n := m["count"].(type) {
	case int:
		ref.Count = n
	case int64:
		ref.Count = int(n)
	case float64:
		ref.Count = int(n)
	}
	if ref.File == "" || m["format"] != Format {
		return Ref{}, ErrBadRef
	}
	return ref, nil
}

// Wanted reports whether the output input of a node asks for a file.
func Wanted(input *workflow.FunctionInput) (bool, error) {
	switch input.GetStr("output") {
	case "", "values":
		return false, nil
	case "file":
		return true, nil
	}
	return false, ErrBadOutput
}

// Key returns the key the author gave, or a temporary one that is deleted with the execution.
func Key(execInfo *workflow.ExecutionInfo, given string) string {
	if given != "" {
		return given
	}
	return TempKey(execInfo, ".jsonl.gz")
}

// TempKey names a file of this run of a node that is deleted with the execution.
func TempKey(execInfo *workflow.ExecutionInfo, suffix string) string {
	return fmt.Sprintf("tmp/%s/%s%s", execInfo.WorkflowID, execInfo.ExecID, suffix)
}

// Write stores the rows that produce passes to add. The file only exists once produce returned
// without an error.
func Write(ctx context.Context, store *files.Store, key, dataModel string, produce func(add func(row any) error) error) (Ref, error) {
	reader, writer := io.Pipe()
	type stored struct {
		key string
		err error
	}
	done := make(chan stored, 1)
	go func() {
		cleaned, err := putStream(ctx, store, key, reader)
		// Unblocks produce when the store stopped reading.
		_ = reader.CloseWithError(errors.Join(err, io.ErrClosedPipe))
		done <- stored{cleaned, err}
	}()

	count := 0
	err := compress(writer, func(encoder *json.Encoder) error {
		return produce(func(row any) error {
			count++
			return encoder.Encode(row)
		})
	})
	_ = writer.CloseWithError(err) // a nil error ends the file
	result := <-done
	if err != nil && !errors.Is(err, io.ErrClosedPipe) {
		return Ref{}, err
	}
	if result.err != nil {
		return Ref{}, result.err
	}
	return Ref{File: result.key, DataModel: dataModel, Count: count}, nil
}

// putStream turns a panic into an error: in a goroutine it would stop the engine.
func putStream(ctx context.Context, store *files.Store, key string, r io.Reader) (cleaned string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("storing the rows failed: %v", p)
		}
	}()
	return store.PutStream(ctx, key, r)
}

func compress(w io.Writer, write func(*json.Encoder) error) error {
	// The fastest level: rows are text, which it already makes several times smaller.
	zipped, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	buffered := bufio.NewWriterSize(zipped, 64<<10)
	encoder := json.NewEncoder(buffered)
	encoder.SetEscapeHTML(false)
	if err := write(encoder); err != nil {
		return err
	}
	if err := buffered.Flush(); err != nil {
		return err
	}
	return zipped.Close()
}

// Read calls each with the rows of the file in order, after leaving out the first skip rows. line
// starts at 1.
func Read(ctx context.Context, store *files.Store, ref Ref, skip int, each func(line int, row map[string]any) error) error {
	body, err := store.Open(ctx, ref.File)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	unzipped, err := gzip.NewReader(bufio.NewReaderSize(body, 256<<10))
	if err != nil {
		return fmt.Errorf("read %s: %w", ref.File, err)
	}
	lines := bufio.NewScanner(unzipped)
	lines.Buffer(make([]byte, 0, 64<<10), maxRowBytes)
	decoder := NewDecoder()
	line := 0
	for lines.Scan() {
		line++
		if line <= skip {
			continue
		}
		row, err := decoder.Decode(lines.Bytes())
		if err != nil {
			return fmt.Errorf("read %s, line %d: %w", ref.File, line, err)
		}
		if err := each(line, row); err != nil {
			return err
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return fmt.Errorf("read %s, line %d: %w", ref.File, line+1, ErrRowTooLarge)
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read %s: %w", ref.File, err)
	}
	return nil
}

// Decoder reads the lines of a file of rows. Whole numbers stay exact, where float64 would change
// those over 2^53. It reads token by token, which is about three times as fast as json.Decoder.
type Decoder struct {
	line   bytes.Reader
	tokens *jsontext.Decoder
}

// NewDecoder creates a Decoder. It is not safe for concurrent use.
func NewDecoder() *Decoder {
	return &Decoder{tokens: new(jsontext.Decoder)}
}

// Decode reads one line.
func (d *Decoder) Decode(line []byte) (map[string]any, error) {
	d.line.Reset(line)
	// The same as json.Unmarshal accepts, since other tools may have written the file.
	d.tokens.Reset(&d.line, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if d.tokens.PeekKind() != jsontext.KindBeginObject {
		if _, err := d.tokens.ReadValue(); err != nil {
			return nil, err
		}
		return nil, errors.New("it is not an object")
	}
	v, err := d.value()
	if err != nil {
		return nil, err
	}
	row, _ := v.(map[string]any)
	return row, nil
}

func (d *Decoder) value() (any, error) {
	token, err := d.tokens.ReadToken()
	if err != nil {
		return nil, err
	}
	switch token.Kind() {
	case jsontext.KindTrue, jsontext.KindFalse:
		return token.Bool(), nil
	case jsontext.KindString:
		return token.String(), nil
	case jsontext.KindNumber:
		return plainNumber(token.String()), nil
	case jsontext.KindBeginObject:
		return d.object()
	case jsontext.KindBeginArray:
		return d.array()
	}
	return nil, nil
}

func (d *Decoder) object() (any, error) {
	out := map[string]any{}
	for d.tokens.PeekKind() != jsontext.KindEndObject {
		token, err := d.tokens.ReadToken()
		if err != nil {
			return nil, err
		}
		name := token.String()
		if out[name], err = d.value(); err != nil {
			return nil, err
		}
	}
	_, err := d.tokens.ReadToken()
	return out, err
}

func (d *Decoder) array() (any, error) {
	out := []any{}
	for d.tokens.PeekKind() != jsontext.KindEndArray {
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	_, err := d.tokens.ReadToken()
	return out, err
}

func plainNumber(text string) any {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return n
	}
	if n, err := strconv.ParseUint(text, 10, 64); err == nil {
		return n
	}
	n, _ := strconv.ParseFloat(text, 64)
	return n
}

package data

import (
	"bufio"
	"compress/gzip"
	"container/heap"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
)

const (
	// maxRunBytes is how much of a file is sorted in memory at a time. The rest waits on disk.
	maxRunBytes = 48 << 20
	// maxRuns is how many sorted parts are open at once.
	maxRuns = 64
	// maxLineBytes is above the largest row a file can have.
	maxLineBytes = 128 << 20
	// keyBytes is what one sort key takes in memory, without its text.
	keyBytes = 72
)

// sorter sorts more rows than fit in memory: it writes sorted parts to temporary files, then reads
// them side by side and always takes the smallest row.
type sorter struct {
	run      *run
	fields   []sortField
	keys     *keyReader
	runBytes int
	rows     []encodedRow
	bytes    int
	parts    []*os.File
	lines    *rowfile.Decoder
}

type encodedRow struct {
	keys []sortKey
	data []byte
}

func (r *run) sortLarge(items *source, fields []sortField) (map[string]any, error) {
	return newSorter(r, fields, maxRunBytes).sort(items)
}

func newSorter(r *run, fields []sortField, runBytes int) *sorter {
	return &sorter{run: r, fields: fields, keys: newKeyReader(fields), runBytes: runBytes, lines: rowfile.NewDecoder()}
}

func (s *sorter) sort(items *source) (map[string]any, error) {
	defer s.close()
	err := items.each(func(_ int, item any) error {
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		row := encodedRow{keys: s.keys.read(item), data: data}
		s.rows = append(s.rows, row)
		s.bytes += len(data)
		for _, k := range row.keys {
			s.bytes += keyBytes + len(k.text)
		}
		if s.bytes < s.runBytes {
			return nil
		}
		return s.spill()
	})
	if err != nil {
		return nil, err
	}
	if len(s.parts) > 0 && len(s.rows) > 0 {
		if err := s.spill(); err != nil {
			return nil, err
		}
	}
	s.sortRows() // what never went to disk
	return s.run.emit(func(add func(any) error) error {
		addLine := func(line []byte) error {
			item, err := s.decode(line)
			if err != nil {
				return err
			}
			return add(item)
		}
		for _, row := range s.rows {
			if err := addLine(row.data); err != nil {
				return err
			}
		}
		return s.merge(addLine)
	})
}

func (s *sorter) sortRows() {
	slices.SortStableFunc(s.rows, func(a, b encodedRow) int { return compareRows(a.keys, b.keys, s.fields) })
}

// spill sorts the rows in memory and moves them to a new part.
func (s *sorter) spill() error {
	s.sortRows()
	part, err := writePart(func(line func([]byte) error) error {
		for _, row := range s.rows {
			if err := line(row.data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.rows, s.bytes = nil, 0
	s.parts = append(s.parts, part)
	if len(s.parts) < maxRuns {
		return nil
	}
	// One part in place of all, which stays first: rows that compare equal keep their order.
	joined, err := writePart(s.merge)
	if err != nil {
		return err
	}
	s.close()
	s.parts = []*os.File{joined}
	return nil
}

// close deletes the parts.
func (s *sorter) close() {
	for _, part := range s.parts {
		discard(part)
	}
	s.parts = nil
}

func discard(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

// writePart creates a temporary file with the lines that produce passes on.
func writePart(produce func(line func([]byte) error) error) (*os.File, error) {
	f, err := os.CreateTemp("", "fuse-sort-*.gz")
	if err != nil {
		return nil, fmt.Errorf("sort needs a temporary file: %w", err)
	}
	if err := writeLines(f, produce); err != nil {
		discard(f)
		return nil, fmt.Errorf("write a temporary file: %w", err)
	}
	return f, nil
}

func writeLines(w io.Writer, produce func(line func([]byte) error) error) error {
	zipped, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	buffered := bufio.NewWriterSize(zipped, 64<<10)
	err = produce(func(line []byte) error {
		if _, err := buffered.Write(line); err != nil {
			return err
		}
		return buffered.WriteByte('\n')
	})
	if err != nil {
		return err
	}
	return errors.Join(buffered.Flush(), zipped.Close())
}

func (s *sorter) decode(line []byte) (any, error) {
	row, err := s.lines.Decode(line)
	if err != nil {
		return nil, err
	}
	s.run.budget = newBudget()
	return s.run.budget.clean(row)
}

// cursor is the next row of one part.
type cursor struct {
	part  int
	lines *bufio.Scanner
	keys  []sortKey
	line  []byte
}

func (s *sorter) next(c *cursor) (bool, error) {
	if !c.lines.Scan() {
		return false, c.lines.Err()
	}
	c.line = c.lines.Bytes()
	item, err := s.decode(c.line)
	if err != nil {
		return false, err
	}
	c.keys = s.keys.read(item)
	return true, nil
}

// cursors is a heap with the smallest row on top. Of equal rows, the one read first wins.
type cursors struct {
	fields []sortField
	list   []*cursor
}

func (h *cursors) Len() int { return len(h.list) }
func (h *cursors) Less(i, j int) bool {
	c := compareRows(h.list[i].keys, h.list[j].keys, h.fields)
	if c == 0 {
		return h.list[i].part < h.list[j].part
	}
	return c < 0
}
func (h *cursors) Swap(i, j int) { h.list[i], h.list[j] = h.list[j], h.list[i] }
func (h *cursors) Push(x any)    { h.list = append(h.list, x.(*cursor)) }
func (h *cursors) Pop() any {
	last := h.list[len(h.list)-1]
	h.list = h.list[:len(h.list)-1]
	return last
}

// merge passes the rows of all parts to line, in order.
func (s *sorter) merge(line func([]byte) error) error {
	open := &cursors{fields: s.fields}
	for i, part := range s.parts {
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			return err
		}
		unzipped, err := gzip.NewReader(bufio.NewReaderSize(part, 64<<10))
		if err != nil {
			return err
		}
		c := &cursor{part: i, lines: bufio.NewScanner(unzipped)}
		c.lines.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
		found, err := s.next(c)
		if err != nil {
			return err
		}
		if found {
			open.list = append(open.list, c)
		}
	}
	heap.Init(open)
	for open.Len() > 0 {
		if err := s.run.step(); err != nil {
			return err
		}
		first := open.list[0]
		if err := line(first.line); err != nil {
			return err
		}
		found, err := s.next(first)
		if err != nil {
			return err
		}
		if found {
			heap.Fix(open, 0)
		} else {
			heap.Pop(open)
		}
	}
	return nil
}

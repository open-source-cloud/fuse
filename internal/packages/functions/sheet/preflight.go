package sheet

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// Limits checked on the raw XLSX before excelize opens it. excelize expands every row up to its
// last used column and copies shared strings into each cell, so a few kilobytes of XML can ask
// for gigabytes. The preflight streams the parts with encoding/xml and refuses such files.
const (
	// maxSheetCells caps, per sheet, the cells excelize would allocate: the sum over rows of the
	// last used column. It also bounds appends, which load the whole sheet.
	maxSheetCells = maxCells
	// maxMergeCells caps merged ranges per sheet (excelize checks overlaps in O(n^2)).
	maxMergeCells = 10_000
	// maxSharedStringChars is Excel's own limit for one cell.
	maxSharedStringChars = 32_767
	// maxSheetStringBytes caps, per sheet, the bytes of shared strings its cells reference,
	// since each reference becomes a copy.
	maxSheetStringBytes = 64 << 20
	// maxColumn is the last column Excel allows (XFD).
	maxColumn = 16_384
)

// ErrXLSXTooLarge is returned when a workbook would expand past the preflight limits
var ErrXLSXTooLarge = errors.New("xlsx expands past the limits for this engine")

// ErrXLSXUnreadable is returned when an XML part cannot be checked. The preflight fails
// closed: a part it cannot parse could still be one excelize expands.
var ErrXLSXUnreadable = errors.New("xlsx has a part that cannot be checked")

// newXMLDecoder decodes any encoding a part declares, as excelize does, so a declaration
// such as ISO-8859-1 cannot hide a part from the preflight.
func newXMLDecoder(r io.Reader) *xml.Decoder {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charset.NewReaderLabel
	return dec
}

// partError keeps limit errors as they are and turns any other decode error into
// ErrXLSXUnreadable.
func partError(name string, err error) error {
	if errors.Is(err, ErrXLSXTooLarge) {
		return err
	}
	return fmt.Errorf("%w: %s: %w", ErrXLSXUnreadable, name, err)
}

// preflightXLSX checks a workbook before it is opened. Parts are chosen by their root element,
// not by their path, so a sheet that the workbook relationships place anywhere, under any case
// or with backslashes, is still checked. A file that is not a zip, or a part that cannot be
// opened, is left to excelize, which reports the real error. An XML part that cannot be
// parsed is refused.
func preflightXLSX(data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil
	}
	if err := checkNames(zr.File); err != nil {
		return err
	}
	budget := &unzipBudget{left: unzipSizeLimit}
	var sheets []*zip.File
	var stringLens []int
	sharedStrings := 0
	for _, f := range zr.File {
		root, rootErr := rootElement(f, budget)
		if rootErr != nil {
			return rootErr
		}
		switch root {
		case "sst":
			sharedStrings++
			if sharedStrings > 1 {
				return fmt.Errorf("%w: more than one shared string table", ErrXLSXTooLarge)
			}
			if stringLens, err = sharedStringLengths(f, budget); err != nil {
				return err
			}
		case "worksheet", "chartsheet", "dialogsheet", "macrosheet":
			sheets = append(sheets, f)
		}
	}
	for _, f := range sheets {
		if err := checkWorksheet(f, stringLens, budget); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// checkNames refuses archives with two entries whose names differ only by case or slash
// direction, since readers disagree on which one a path means.
func checkNames(entries []*zip.File) error {
	seen := make(map[string]bool, len(entries))
	for _, f := range entries {
		name := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "/"))
		if seen[name] {
			return fmt.Errorf("%w: duplicate part %s", ErrXLSXTooLarge, f.Name)
		}
		seen[name] = true
	}
	return nil
}

// rootElement returns the local name of an entry's first XML element, or "" when the entry is
// not XML (an image or a binary part). An entry that is named .xml or .rels, or starts like
// XML, and cannot be parsed is refused.
func rootElement(f *zip.File, budget *unzipBudget) (string, error) {
	rc, r, err := budget.open(f)
	if err != nil {
		return "", nil //nolint:nilerr // excelize reports unreadable parts
	}
	defer func() { _ = rc.Close() }()
	br := bufio.NewReader(r)
	head, peekErr := br.Peek(512)
	if errors.Is(peekErr, ErrXLSXTooLarge) {
		return "", peekErr
	}
	if !looksLikeXML(f.Name, head) {
		return "", nil
	}
	dec := newXMLDecoder(br)
	for {
		tok, tokErr := dec.Token()
		if tokErr != nil {
			return "", partError(f.Name, tokErr)
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start.Name.Local, nil
		}
	}
}

func looksLikeXML(name string, head []byte) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".xml") || strings.HasSuffix(lower, ".rels") {
		return true
	}
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	head = bytes.TrimLeft(head, " \t\r\n")
	return bytes.HasPrefix(head, []byte("<"))
}

// unzipBudget bounds the bytes the preflight inflates across all parts.
type unzipBudget struct{ left int64 }

func (b *unzipBudget) open(f *zip.File) (io.ReadCloser, io.Reader, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, nil, err
	}
	return rc, &budgetReader{r: rc, b: b}, nil
}

type budgetReader struct {
	r io.Reader
	b *unzipBudget
}

func (r *budgetReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.b.left -= int64(n)
	if r.b.left < 0 {
		return n, fmt.Errorf("%w: unzips to more than %d bytes", ErrXLSXTooLarge, unzipSizeLimit)
	}
	return n, err
}

// sharedStringLengths returns the length in bytes of each shared string, refusing strings longer
// than Excel allows.
func sharedStringLengths(f *zip.File, budget *unzipBudget) ([]int, error) {
	rc, r, err := budget.open(f)
	if err != nil {
		return nil, nil //nolint:nilerr // excelize reports unreadable parts
	}
	defer func() { _ = rc.Close() }()
	dec := newXMLDecoder(r)
	var lens []int
	inItem, inText := false, false
	size, chars := 0, 0
	for {
		tok, tokErr := dec.Token()
		if errors.Is(tokErr, io.EOF) {
			return lens, nil
		}
		if tokErr != nil {
			return nil, partError(f.Name, tokErr)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inItem, size, chars = true, 0, 0
			case "t":
				inText = inItem
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				inItem = false
				lens = append(lens, size)
			case "t":
				inText = false
			}
		case xml.CharData:
			if inText {
				size += len(t)
				chars += utf8.RuneCount(t)
				if chars > maxSharedStringChars {
					return nil, fmt.Errorf("%w: a shared string is longer than %d characters", ErrXLSXTooLarge, maxSharedStringChars)
				}
			}
		}
	}
}

// sheetCounter adds up what excelize would allocate for one worksheet.
type sheetCounter struct {
	stringLens  []int
	cells       int
	stringBytes int
	merges      int
	row         int
	rowMaxCol   int
	col         int
	cellIsShare bool
	inValue     bool
}

func checkWorksheet(f *zip.File, stringLens []int, budget *unzipBudget) error {
	rc, r, err := budget.open(f)
	if err != nil {
		return nil //nolint:nilerr // excelize reports unreadable parts
	}
	defer func() { _ = rc.Close() }()
	c := &sheetCounter{stringLens: stringLens}
	dec := newXMLDecoder(r)
	for {
		tok, tokErr := dec.Token()
		if errors.Is(tokErr, io.EOF) {
			return nil
		}
		if tokErr != nil {
			return partError(f.Name, tokErr)
		}
		if err := c.token(tok); err != nil {
			return err
		}
	}
}

func (c *sheetCounter) token(tok xml.Token) error {
	switch t := tok.(type) {
	case xml.StartElement:
		return c.start(t)
	case xml.EndElement:
		switch t.Name.Local {
		case "row":
			return c.endRow()
		case "v":
			c.inValue = false
		}
	case xml.CharData:
		if c.inValue && c.cellIsShare {
			return c.addString(string(t))
		}
	}
	return nil
}

func (c *sheetCounter) start(t xml.StartElement) error {
	switch t.Name.Local {
	case "row":
		c.row++
		if r := attr(t, "r"); r != "" {
			if n, err := strconv.Atoi(r); err == nil {
				c.row = n
			}
		}
		c.rowMaxCol, c.col = 0, 0
	case "c":
		c.col++
		if ref := attr(t, "r"); ref != "" {
			if col := columnOf(ref); col > 0 {
				c.col = col
			}
		}
		c.rowMaxCol = max(c.rowMaxCol, min(c.col, maxColumn))
		c.cellIsShare = attr(t, "t") == "s"
	case "v":
		c.inValue = true
	case "mergeCell":
		c.merges++
		if c.merges > maxMergeCells {
			return fmt.Errorf("%w: more than %d merged ranges", ErrXLSXTooLarge, maxMergeCells)
		}
	}
	return nil
}

func (c *sheetCounter) endRow() error {
	c.cells += max(c.rowMaxCol, 1)
	if c.cells > maxSheetCells {
		return fmt.Errorf("%w: rows reach more than %d cells counting empty ones up to each row's last column", ErrXLSXTooLarge, maxSheetCells)
	}
	return nil
}

func (c *sheetCounter) addString(v string) error {
	idx, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || idx < 0 || idx >= len(c.stringLens) {
		return nil
	}
	c.stringBytes += c.stringLens[idx]
	if c.stringBytes > maxSheetStringBytes {
		return fmt.Errorf("%w: cells reference more than %d bytes of shared strings", ErrXLSXTooLarge, maxSheetStringBytes)
	}
	return nil
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// columnOf returns the 1 based column of a cell reference such as "XFD12", or 0.
func columnOf(ref string) int {
	col := 0
	for _, ch := range ref {
		switch {
		case ch >= 'A' && ch <= 'Z':
			col = col*26 + int(ch-'A'+1)
		case ch >= 'a' && ch <= 'z':
			col = col*26 + int(ch-'a'+1)
		default:
			return col
		}
		if col > maxColumn {
			return maxColumn
		}
	}
	return col
}

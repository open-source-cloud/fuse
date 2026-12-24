package sheet

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/xuri/excelize/v2"
)

const (
	minColumnWidth = 9.0 // letters
	maxColumnWidth = 60.0
)

// ErrBadFormats is returned when formats is not an object of column name to format code
var ErrBadFormats = errors.New(`formats must be an object such as {"total": "#,##0.00"}, with columns that exist`)

var (
	// quotedFormat matches the parts of a format code that are plain text, or a color or currency
	quotedFormat = regexp.MustCompile(`"[^"]*"|\\.|\[[^\]]*\]`)
	dateFormat   = regexp.MustCompile(`(?i)[ydhs]`)
)

func formatsInput(input *workflow.FunctionInput, columns []string) (map[int]string, error) {
	var formats map[string]any
	switch v := input.Get("formats").(type) {
	case nil:
		return nil, nil
	case map[string]any:
		formats = v
	default:
		return nil, ErrBadFormats
	}
	out := map[int]string{}
	for i, c := range columns {
		if code, ok := formats[c].(string); ok && code != "" {
			out[i] = code
		}
	}
	if len(out) != len(formats) {
		return nil, ErrBadFormats
	}
	return out, nil
}

// typed turns the text of a cell into the number or date its format shows, so a spreadsheet app
// can add it up or sort it. Text that is neither stays as it is.
func typed(cell any, code string) any {
	s, ok := cell.(string)
	if !ok {
		return cell
	}
	if !dateFormat.MatchString(quotedFormat.ReplaceAllString(code, "")) {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return cell
	}
	for _, layout := range []string{time.DateOnly, "2006-01-02T15:04:05", time.DateTime, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			// Excel has no time zones: keep the time that is written.
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
		}
	}
	return cell
}

// applyFormats sets the number format of the cells of a table that starts at row, and turns their
// text into numbers and dates.
func applyFormats(f *excelize.File, sheet string, table [][]any, row int, formats map[int]string) error {
	if len(table) == 0 {
		return nil
	}
	for column, code := range formats {
		style, err := f.NewStyle(&excelize.Style{CustomNumFmt: &code})
		if err != nil {
			return fmt.Errorf("format %q: %w", code, err)
		}
		for i, cells := range table {
			if column >= len(cells) {
				continue
			}
			cell, err := excelize.CoordinatesToCellName(column+1, row+i)
			if err != nil {
				return err
			}
			if err := f.SetCellValue(sheet, cell, typed(cells[column], code)); err != nil {
				return err
			}
			if err := f.SetCellStyle(sheet, cell, cell, style); err != nil {
				return err
			}
		}
	}
	return nil
}

// styleSheet makes a new sheet easy to read: columns as wide as their text and, with a header, a
// bold first row that stays in view and has filters.
func styleSheet(f *excelize.File, sheet string, table [][]any, header bool) error {
	widths := []float64{}
	for _, row := range table {
		for i, cell := range row {
			if i >= len(widths) {
				widths = append(widths, minColumnWidth)
			}
			widths[i] = min(max(widths[i], float64(len([]rune(cellString(cell)))+3)), maxColumnWidth)
		}
	}
	for i, width := range widths {
		name, err := excelize.ColumnNumberToName(i + 1)
		if err != nil {
			return err
		}
		if err := f.SetColWidth(sheet, name, name, width); err != nil {
			return err
		}
	}
	if !header || len(table[0]) == 0 {
		return nil
	}
	last, err := excelize.CoordinatesToCellName(len(table[0]), 1)
	if err != nil {
		return err
	}
	bold, err := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true},
		Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"F1F3F5"}},
	})
	if err != nil {
		return err
	}
	if err := f.SetCellStyle(sheet, "A1", last, bold); err != nil {
		return err
	}
	if err := f.SetPanes(sheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return err
	}
	end, err := excelize.CoordinatesToCellName(len(table[0]), len(table))
	if err != nil {
		return err
	}
	return f.AutoFilter(sheet, "A1:"+end, nil)
}

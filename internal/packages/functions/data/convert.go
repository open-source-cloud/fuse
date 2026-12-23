package data

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	toText     = "string"
	toInt      = "int"
	toNumber   = "number"
	toBool     = "bool"
	toDate     = "date"
	toDatetime = "datetime"
)

// errConvert is wrapped when a value cannot be read as the wanted type
var errConvert = errors.New("cannot read")

func convertMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		required("fields", typeList, "Fields to convert: a list of {field, type}. type is string, int, number, bool, date (2026-12-23) or datetime (RFC 3339). "+
			"Optional: decimal (\".\" or \",\", the decimal separator of the text), format (how the date is written, e.g. DD/MM/YYYY or DD/MM/YYYY HH:mm), "+
			"timezone (of a date without one, e.g. America/Sao_Paulo) and default (used when the value is missing, null or empty)"),
		onErrorParam,
	}, append([]workflow.ParameterSchema{itemsOutput, countOutput}, errorsOutput...))
}

// conversion is how one field is converted.
type conversion struct {
	field, to string
	decimal   string
	layouts   []string
	location  *time.Location
	fallback  any
}

func convertItems(r *run) (map[string]any, error) {
	items, err := r.objects("items")
	if err != nil {
		return nil, err
	}
	specs, err := r.objects("fields")
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("%w: fields needs at least one {field, type}", ErrInput)
	}
	conversions := make([]conversion, len(specs))
	for i, spec := range specs {
		if conversions[i], err = newConversion(spec); err != nil {
			return nil, fmt.Errorf("fields[%d]: %w", i, err)
		}
	}
	failed, err := r.itemErrors()
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(items))
	for i, item := range items {
		if err := r.step(); err != nil {
			return nil, err
		}
		converted, err := convertItem(item, conversions)
		if err != nil {
			if err := failed.add(i, err); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, converted)
	}
	return failed.output(out), nil
}

func convertItem(item map[string]any, conversions []conversion) (map[string]any, error) {
	for _, c := range conversions {
		v, found := lookup(item, c.field)
		if !found && c.fallback == nil {
			continue
		}
		converted, err := c.convert(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.field, err)
		}
		if !setField(item, c.field, converted) {
			return nil, fmt.Errorf("%w: cannot write %s", ErrInput, c.field)
		}
	}
	return item, nil
}

// setField writes the field that lookup reads. The item is a copy made by clean.
func setField(item any, path string, v any) bool {
	head, rest, nested := strings.Cut(path, ".")
	switch t := item.(type) {
	case map[string]any:
		if _, found := t[path]; found || !nested {
			t[path] = v
			return true
		}
		return setField(t[head], rest, v)
	case []any:
		current, found := listItem(t, head)
		if !found {
			return false
		}
		if nested {
			return setField(current, rest, v)
		}
		i, _ := strconv.Atoi(head)
		t[i] = v
		return true
	}
	return false
}

func newConversion(spec map[string]any) (conversion, error) {
	c := conversion{location: time.UTC, decimal: ".", fallback: spec["default"]}
	text := map[string]string{}
	for _, name := range []string{"field", "type", "decimal", "format", "timezone"} {
		s, ok := spec[name].(string)
		if !ok && spec[name] != nil {
			return c, fmt.Errorf("%w: %s must be text", ErrInput, name)
		}
		text[name] = s
	}
	c.field, c.to = text["field"], text["type"]
	if c.field == "" {
		return c, fmt.Errorf("%w: field is required", ErrInput)
	}
	switch c.to {
	case toText, toInt, toNumber, toBool, toDate, toDatetime:
	default:
		return c, fmt.Errorf("%w: type must be string, int, number, bool, date or datetime, got %q", ErrInput, c.to)
	}
	switch text["decimal"] {
	case "":
	case ".", ",":
		c.decimal = text["decimal"]
	default:
		return c, fmt.Errorf("%w: decimal must be . or ,", ErrInput)
	}
	c.layouts = isoLayouts
	if f := text["format"]; f != "" {
		layout, err := dateLayout(f)
		if err != nil {
			return c, err
		}
		c.layouts = []string{layout}
	}
	if zone := text["timezone"]; zone != "" {
		location, err := time.LoadLocation(zone)
		if err != nil {
			return c, fmt.Errorf("%w: unknown timezone %q", ErrInput, zone)
		}
		c.location = location
	}
	return c, nil
}

// convert returns null for a null value. Empty text is null too, unless text is wanted.
func (c conversion) convert(v any) (any, error) {
	s, isText := v.(string)
	if v == nil || (isText && strings.TrimSpace(s) == "" && (c.to != toText || c.fallback != nil)) {
		return c.fallback, nil
	}
	switch c.to {
	case toInt:
		return c.integer(v)
	case toNumber:
		return c.number(v)
	case toBool:
		return boolean(v)
	case toDate, toDatetime:
		return c.date(v)
	}
	return textOf(v), nil
}

func unreadable(v any, as string) error {
	s := []rune(textOf(v))
	if len(s) > 60 {
		s = append(s[:60], []rune("...")...)
	}
	return fmt.Errorf("%w %q as %s", errConvert, string(s), as)
}

// currency matches the symbols a money value may start with.
var currency = regexp.MustCompile(`^([+-]?)\s*(?:R\$|US\$|\$|€|£)\s*`)

// numberFormats is how a number may be written, by decimal separator. Thousands separators are
// only read in groups of three, so 1.50 with a decimal comma is an error and not 150.
var numberFormats = map[string]*regexp.Regexp{
	".": regexp.MustCompile(`^[+-]?(\d+|\d{1,3}(,\d{3})+)?(\.\d+)?([eE][+-]?\d+)?$`),
	",": regexp.MustCompile(`^[+-]?(\d+|\d{1,3}(\.\d{3})+)?(,\d+)?$`),
}

func (c conversion) number(v any) (any, error) {
	switch t := v.(type) {
	case int, float64:
		return t, nil
	case string:
		s := currency.ReplaceAllString(strings.TrimSpace(t), "$1")
		if !numberFormats[c.decimal].MatchString(s) {
			return nil, unreadable(v, "a number")
		}
		if c.decimal == "," {
			s = strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), ",", ".")
		} else {
			s = strings.ReplaceAll(s, ",", "")
		}
		if i, err := strconv.Atoi(s); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, unreadable(v, "a number")
		}
		return f, nil
	}
	return nil, unreadable(v, "a number")
}

func (c conversion) integer(v any) (any, error) {
	n, err := c.number(v)
	if err != nil {
		return nil, unreadable(v, "a whole number")
	}
	f, isFloat := n.(float64)
	if !isFloat {
		return n, nil
	}
	// Past 2^53 a float no longer holds every whole number.
	if f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return nil, unreadable(v, "a whole number")
	}
	return int(f), nil
}

func boolean(v any) (any, error) {
	switch strings.ToLower(strings.TrimSpace(textOf(v))) {
	case "true", "1", "yes", "y", "sim", "s":
		return true, nil
	case "false", "0", "no", "n", "não", "nao":
		return false, nil
	}
	return nil, unreadable(v, "true or false")
}

var isoLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	time.DateOnly,
}

func (c conversion) date(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, unreadable(v, "a date")
	}
	for _, layout := range c.layouts {
		t, err := time.ParseInLocation(layout, strings.TrimSpace(s), c.location)
		if err != nil {
			continue
		}
		if c.to == toDate {
			return t.Format(time.DateOnly), nil
		}
		return t.Format(time.RFC3339Nano), nil
	}
	return nil, unreadable(v, "a date")
}

// dateTokens are the parts of a format, with the Go layout of each. Longer ones come first.
var dateTokens = []struct{ token, layout string }{
	{"YYYY", "2006"}, {"YY", "06"},
	{"MM", "01"}, {"DD", "02"},
	{"HH", "15"}, {"mm", "04"}, {"ss", "05"}, {"SSS", "000"},
	{"Z", "Z07:00"},
	{"M", "1"}, {"D", "2"},
}

// dateLayout turns a format such as DD/MM/YYYY into a Go layout.
func dateLayout(format string) (string, error) {
	var sb strings.Builder
	rest := format
next:
	for rest != "" {
		for _, t := range dateTokens {
			if strings.HasPrefix(rest, t.token) {
				sb.WriteString(t.layout)
				rest = rest[len(t.token):]
				continue next
			}
		}
		if !strings.ContainsRune(" /-.:,T", rune(rest[0])) {
			return "", fmt.Errorf("%w: format %q: use YYYY, YY, MM, M, DD, D, HH, mm, ss, SSS and Z, e.g. DD/MM/YYYY HH:mm", ErrInput, format)
		}
		sb.WriteByte(rest[0])
		rest = rest[1:]
	}
	return sb.String(), nil
}

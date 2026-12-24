package datamodel

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	anyDecimal = regexp.MustCompile(AnyDecimal)
	anyUUID    = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// Read returns v, which is not null, as the type of the field: int64, float64, bool or string. A
// date is written 2006-01-02 and a date with a time in RFC 3339, in UTC.
func (f Field) Read(v any) (any, error) {
	if !isType(v, f.Type) {
		read, err := readAs(v, f.Type)
		if err != nil {
			return nil, err
		}
		v = read
	}
	switch f.Type {
	case typeInteger:
		text, _ := wholeNumber(v)
		i, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, unreadable(v, f.Type)
		}
		return i, nil
	case typeNumber:
		if value, ok := float(v); ok {
			return value, nil
		}
		text, _ := wholeNumber(v)
		return strconv.ParseFloat(text, 64)
	case typeString:
		return f.readText(v.(string))
	}
	return v, nil
}

func (f Field) readText(text string) (any, error) {
	switch f.Format {
	case formatDate:
		return readTime(text, f.Format)
	case formatDateTime:
		read, err := readTime(text, f.Format)
		if err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, read.(string))
		return t.UTC().Format(time.RFC3339Nano), err
	case "uuid":
		if !anyUUID.MatchString(text) {
			return nil, unreadable(text, f.Format)
		}
		return strings.ToLower(text), nil
	}
	if _, _, ok := f.Decimal(); ok && !anyDecimal.MatchString(text) {
		return nil, unreadable(text, "a decimal number")
	}
	return text, nil
}

// Join puts an object back together from values as Split takes it apart. A value that is null where
// the model does not accept null is left out, and so is an object without any value.
func Join(values []any, fields []Field) (map[string]any, error) {
	object := map[string]any{}
	for i, f := range fields {
		value := values[i]
		if value != nil {
			read, err := f.Read(value)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name(), err)
			}
			value = read
		} else if !f.AcceptsNull || len(f.Path) > 1 && !anyUnder(f.Path[:len(f.Path)-1], values, fields) {
			continue
		}
		Put(object, f.Path, value)
	}
	return object, nil
}

func anyUnder(prefix []string, values []any, fields []Field) bool {
	for i, f := range fields {
		if values[i] != nil && HasPrefix(f.Path, prefix) {
			return true
		}
	}
	return false
}

// HasPrefix reports whether path is inside the object prefix leads to.
func HasPrefix(path, prefix []string) bool {
	if len(path) <= len(prefix) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

// Put sets the value at path, making the objects on the way.
func Put(object map[string]any, path []string, value any) {
	for _, name := range path[:len(path)-1] {
		next, ok := object[name].(map[string]any)
		if !ok {
			next = map[string]any{}
			object[name] = next
		}
		object = next
	}
	object[path[len(path)-1]] = value
}

package data

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

const (
	// maxValues caps the values (objects, lists and cells) a list may hold, going in or out.
	maxValues = 2_000_000
	// maxText caps the bytes of text a list may hold, going in or out.
	maxText = 64 << 20
	// maxDepth caps how deep objects and lists may nest.
	maxDepth = 100
)

var (
	// ErrTooLarge is returned when data goes past maxValues, maxText or maxDepth
	ErrTooLarge = fmt.Errorf("data is too large: at most %d values, %d MiB of text and %d levels", maxValues, maxText>>20, maxDepth)
	// ErrSecret is returned when a resolved secret is given as data, since results are stored
	ErrSecret = errors.New("a secret cannot be used as data")
	// ErrNotFinite is returned for NaN and infinity, which JSON cannot hold
	ErrNotFinite = errors.New("the result is not a finite number")
)

// budget counts what a result holds. A value that appears twice counts twice, because it is
// written twice when the result is stored: without this, a short expression that repeats a
// list inside itself could produce gigabytes.
type budget struct {
	values int
	text   int
}

func newBudget() budget {
	return budget{values: maxValues, text: maxText}
}

func (b *budget) spend(values, text int) error {
	b.values -= values
	b.text -= text
	if b.values < 0 || b.text < 0 {
		return ErrTooLarge
	}
	return nil
}

// size is what a value costs in a budget.
type size struct {
	values int
	text   int
}

func (s size) plus(o size) size { return size{s.values + o.values, s.text + o.text} }

// sizeOf measures clean data.
func sizeOf(v any) size {
	total := size{values: 1}
	switch t := v.(type) {
	case string:
		total.text = len(t)
	case []any:
		for _, item := range t {
			total = total.plus(sizeOf(item))
		}
	case map[string]any:
		for k, item := range t {
			total = total.plus(sizeOf(item))
			total.text += len(k)
		}
	}
	return total
}

// clean copies v into plain JSON data: nil, bool, int, float64, string, []any and
// map[string]any. Times become RFC 3339 text.
func (b *budget) clean(v any) (any, error) { return b.cleanAt(v, 0) }

func (b *budget) cleanAt(v any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, ErrTooLarge
	}
	if err := b.spend(1, 0); err != nil {
		return nil, err
	}
	switch t := v.(type) {
	case nil, bool, int:
		return t, nil
	case string:
		return t, b.spend(0, len(t))
	case float64:
		return finite(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			c, err := b.cleanAt(item, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			c, err := b.cleanAt(item, depth+1)
			if err != nil {
				return nil, err
			}
			if err := b.spend(0, len(k)); err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	}
	return b.cleanOther(v, depth)
}

func (b *budget) cleanOther(v any, depth int) (any, error) {
	switch t := v.(type) {
	case secrets.SecretValue, *secrets.SecretValue:
		return nil, ErrSecret
	case time.Time:
		return t.Format(time.RFC3339Nano), nil
	case time.Duration:
		return t.String(), nil
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return nil, err
		}
		return finite(f)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return int(rv.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if u := rv.Uint(); u <= math.MaxInt64 {
			return int(u), nil // #nosec G115 -- checked above
		}
		return float64(rv.Uint()), nil
	case reflect.Float32:
		return finite(rv.Float())
	case reflect.Slice, reflect.Array:
		return b.cleanList(rv, depth)
	case reflect.Map:
		return b.cleanMap(rv, depth)
	}
	return nil, fmt.Errorf("%w: a value of type %T is not data", ErrInput, v)
}

func (b *budget) cleanList(rv reflect.Value, depth int) (any, error) {
	if err := b.spend(rv.Len(), 0); err != nil { // before allocating
		return nil, err
	}
	b.values += rv.Len()
	out := make([]any, rv.Len())
	for i := range out {
		c, err := b.cleanAt(rv.Index(i).Interface(), depth+1)
		if err != nil {
			return nil, err
		}
		out[i] = c
	}
	return out, nil
}

// cleanMap turns other maps, such as the result of groupBy, into objects with text keys.
func (b *budget) cleanMap(rv reflect.Value, depth int) (any, error) {
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		c, err := b.cleanAt(iter.Value().Interface(), depth+1)
		if err != nil {
			return nil, err
		}
		key := textOf(iter.Key().Interface())
		if err := b.spend(0, len(key)); err != nil {
			return nil, err
		}
		if _, repeated := out[key]; repeated {
			return nil, fmt.Errorf("%w: two keys are written as %q", ErrInput, key)
		}
		out[key] = c
	}
	return out, nil
}

func finite(f float64) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, ErrNotFinite
	}
	return f, nil
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "nothing"
	case bool:
		return "true or false"
	case int, float64:
		return "a number"
	case string:
		return "text"
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}

// textOf writes a value the way it reads in a file: 2 and not 2.0 or 2e+00.
func textOf(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case []any, map[string]any:
		if b, err := json.Marshal(t); err == nil {
			return string(b)
		}
	}
	return fmt.Sprint(v)
}

// lookup reads a field. A name that exists as written wins, so columns with dots in their name
// work; otherwise dots go into nested objects and lists, as in address.city or phones.0.
func lookup(item any, path string) (any, bool) {
	if m, ok := item.(map[string]any); ok {
		if v, found := m[path]; found {
			return v, true
		}
	}
	head, rest, nested := strings.Cut(path, ".")
	if !nested {
		if l, ok := item.([]any); ok {
			return listItem(l, path)
		}
		return nil, false
	}
	next, found := lookup(item, head)
	if !found {
		return nil, false
	}
	return lookup(next, rest)
}

func listItem(l []any, index string) (any, bool) {
	i, err := strconv.Atoi(index)
	if err != nil || i < 0 || i >= len(l) {
		return nil, false
	}
	return l[i], true
}

// without returns a copy of m that lacks the field at path. Objects off the path are shared.
func without(m map[string]any, path string) map[string]any {
	out := copyOf(m)
	if _, found := m[path]; found {
		delete(out, path)
		return out
	}
	head, rest, nested := strings.Cut(path, ".")
	if child, ok := m[head].(map[string]any); nested && ok {
		out[head] = without(child, rest)
	}
	return out
}

func copyOf(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func lastSegment(path string) string {
	return path[strings.LastIndex(path, ".")+1:]
}

// keyOf gives equal values the same text and different values different texts. Numbers are
// equal by value, and the text "1" is not the number 1.
func keyOf(v any) string {
	var sb strings.Builder
	writeKey(&sb, v)
	return sb.String()
}

func writeKey(sb *strings.Builder, v any) {
	switch t := v.(type) {
	case nil:
		sb.WriteByte('z')
	case bool, int, float64:
		if t == 0.0 {
			t = 0 // -0 is 0
		}
		sb.WriteByte('v')
		sb.WriteString(textOf(t))
		sb.WriteByte(';')
	case string:
		sb.WriteByte('s')
		sb.WriteString(strconv.Itoa(len(t)))
		sb.WriteByte(':')
		sb.WriteString(t)
	case []any:
		sb.WriteByte('[')
		for _, item := range t {
			writeKey(sb, item)
		}
		sb.WriteByte(']')
	case map[string]any:
		sb.WriteByte('{')
		for _, k := range sortedKeys(t) {
			writeKey(sb, k)
			writeKey(sb, t[k])
		}
		sb.WriteByte('}')
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// fieldsKey is keyOf over several fields. complete is false when any of them is missing or null.
func fieldsKey(item any, fields []string) (key string, complete bool) {
	var sb strings.Builder
	complete = true
	for _, f := range fields {
		v, _ := lookup(item, f)
		if v == nil {
			complete = false
		}
		writeKey(&sb, v)
	}
	return sb.String(), complete
}

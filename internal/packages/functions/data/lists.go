package data

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const (
	orderAsc  = "asc"
	orderDesc = "desc"
	keepFirst = "first"
	keepLast  = "last"
)

func sortMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("by", typeList, "Fields to sort by, first one first: a field name, or {field, order} with order asc (default) or desc. Not needed when the items are plain values", nil),
		param("order", typeString, "asc (default) or desc, for the fields in by that do not set their own", orderAsc).OneOf(orderAsc, orderDesc),
	}, nil)
}

type sortField struct {
	field string // empty for the item itself
	desc  bool
}

// sortKey is a value ready to compare. Rank puts numbers before text, then booleans, then the rest.
type sortKey struct {
	rank int
	num  any
	text []byte
}

const (
	rankNumber = iota
	rankText
	rankOther
	rankNone
)

func sortItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	fields, err := r.sortFields()
	if err != nil {
		return nil, err
	}
	if r.large {
		return r.sortLarge(items, fields)
	}
	keys := newKeyReader(fields)
	rows := make([]sortRow, 0, len(items.items))
	if err := items.each(func(_ int, item any) error {
		rows = append(rows, sortRow{item: item, keys: keys.read(item)})
		return nil
	}); err != nil {
		return nil, err
	}
	slices.SortStableFunc(rows, func(a, b sortRow) int { return compareRows(a.keys, b.keys, fields) })
	return r.emit(func(add func(any) error) error {
		for i := range rows {
			if err := add(rows[i].item); err != nil {
				return err
			}
		}
		return nil
	})
}

type sortRow struct {
	item any
	keys []sortKey
}

// keyReader reads the values that rows are sorted by.
type keyReader struct {
	fields   []sortField
	collator *collate.Collator
	buf      collate.Buffer
}

func newKeyReader(fields []sortField) *keyReader {
	// The root collation orders accented letters next to the plain ones: Agua, Água, Bola.
	return &keyReader{fields: fields, collator: collate.New(language.Und)}
}

func (k *keyReader) read(item any) []sortKey {
	keys := make([]sortKey, len(k.fields))
	for j, f := range k.fields {
		v := item
		if f.field != "" {
			v, _ = lookup(item, f.field)
		}
		keys[j] = newSortKey(v, k.collator, &k.buf)
		k.buf.Reset()
	}
	return keys
}

func compareRows(a, b []sortKey, fields []sortField) int {
	for j, f := range fields {
		if c := compareKeys(a[j], b[j], f.desc); c != 0 {
			return c
		}
	}
	return 0
}

func (r *run) sortFields() ([]sortField, error) {
	order, err := r.choice("order", orderAsc, orderDesc)
	if err != nil {
		return nil, err
	}
	by, err := r.value("by")
	if err != nil {
		return nil, err
	}
	if by == nil || by == "" {
		return []sortField{{desc: order == orderDesc}}, nil
	}
	list, ok := by.([]any)
	if !ok {
		list = []any{by}
	}
	out := make([]sortField, len(list))
	for i, entry := range list {
		f := sortField{desc: order == orderDesc}
		switch e := entry.(type) {
		case string:
			f.field = e
		case map[string]any:
			f.field, _ = e["field"].(string)
			switch e["order"] {
			case nil, "":
			case orderAsc:
				f.desc = false
			case orderDesc:
				f.desc = true
			default:
				return nil, fmt.Errorf("%w: by[%d].order must be asc or desc", ErrInput, i)
			}
		}
		if f.field == "" {
			return nil, fmt.Errorf("%w: by[%d] must be a field name or {field, order}", ErrInput, i)
		}
		out[i] = f
	}
	return out, nil
}

func newSortKey(v any, collator *collate.Collator, buf *collate.Buffer) sortKey {
	switch t := v.(type) {
	case nil:
		return sortKey{rank: rankNone}
	case int, float64:
		return sortKey{rank: rankNumber, num: t}
	case string:
		key := bytes.Clone(collator.KeyFromString(buf, t))
		// Texts that collate the same still get a fixed order.
		return sortKey{rank: rankText, text: append(append(key, 0, 0), t...)}
	}
	return sortKey{rank: rankOther, text: []byte(textOf(v))}
}

// compareKeys orders two values. Items without a value go last in either order.
func compareKeys(a, b sortKey, desc bool) int {
	if a.rank == rankNone || b.rank == rankNone {
		return a.rank/rankNone - b.rank/rankNone
	}
	c := a.rank - b.rank
	if c == 0 {
		if a.rank == rankNumber {
			c = compareNumbers(a.num, b.num)
		} else {
			c = bytes.Compare(a.text, b.text)
		}
	}
	if desc {
		return -c
	}
	return c
}

func uniqueMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("by", "[]string", "Fields that make an item the same as another. Default: the whole item", nil),
		param("keep", typeString, "Which of the repeated items stays: first (default) or last", keepFirst).OneOf(keepFirst, keepLast),
	}, []workflow.ParameterSchema{
		param("duplicates", typeList, "Items left out. Not returned with rowsFile or output file", nil),
		param("duplicateCount", typeInt, "Number of items left out", nil),
	})
}

// maxUniqueKeys caps the different items of a file that unique remembers. Measured: 5,000,000
// took the process to 480 MB.
const maxUniqueKeys = 2_000_000

func uniqueItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	by, err := r.names("by")
	if err != nil {
		return nil, err
	}
	keep, err := r.choice("keep", keepFirst, keepLast)
	if err != nil {
		return nil, err
	}
	// A hash instead of the key, so the memory does not depend on how long the items are.
	keyFor := func(item any) [16]byte {
		var key string
		if by == nil {
			key = keyOf(item)
		} else {
			key, _ = fieldsKey(item, by)
		}
		sum := sha256.Sum256([]byte(key))
		return [16]byte(sum[:16])
	}
	chosen := map[[16]byte]int{} // key to the index of the item that stays
	choose := func(i int, item any) error {
		key := keyFor(item)
		if _, seen := chosen[key]; !seen || keep == keepLast {
			chosen[key] = i
		}
		if len(chosen) > maxUniqueKeys {
			return fmt.Errorf("%w: unique can tell apart at most %d items", ErrStateTooLarge, maxUniqueKeys)
		}
		return nil
	}
	if keep == keepLast { // which one is the last is only known at the end
		if err := items.each(choose); err != nil {
			return nil, err
		}
	}
	duplicates, duplicateCount := []any{}, 0
	out, err := r.emit(func(add func(any) error) error {
		return items.each(func(i int, item any) error {
			if keep == keepFirst {
				if err := choose(i, item); err != nil {
					return err
				}
			}
			if chosen[keyFor(item)] == i {
				return add(item)
			}
			duplicateCount++
			if !r.large {
				duplicates = append(duplicates, item)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if !r.large {
		out["duplicates"] = duplicates
	}
	out["duplicateCount"] = duplicateCount
	return out, nil
}

func explodeMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("field", typeString, "Field that holds the list, e.g. products or order.products"),
		param("as", typeString, "Name of the field that receives each entry of the list. Default: the last part of field", nil),
		param("merge", typeBool, "Put the fields of each entry directly on the new item, instead of under as. An entry field with the name of an existing one fails unless prefix is set", false),
		param("prefix", typeString, "With merge: text added before the name of each entry field, e.g. product_", nil),
		param("keepEmpty", typeBool, "Keep items whose list is empty or missing, without an entry", false),
	}, nil)
}

type exploder struct {
	run       *run
	field, as string
	prefix    string
	merge     bool
	keepEmpty bool
}

func explodeItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	x := &exploder{run: r}
	if x.field, err = r.text("field"); err != nil {
		return nil, err
	}
	if x.field == "" {
		return nil, fmt.Errorf("%w: field is required", ErrInput)
	}
	if x.as, err = r.text("as"); err != nil {
		return nil, err
	}
	if x.as == "" {
		x.as = lastSegment(x.field)
	}
	if x.prefix, err = r.text("prefix"); err != nil {
		return nil, err
	}
	if x.merge, err = r.flag("merge", false); err != nil {
		return nil, err
	}
	if x.keepEmpty, err = r.flag("keepEmpty", false); err != nil {
		return nil, err
	}
	return r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			if err := x.explode(add, item); err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			return nil
		})
	})
}

func (x *exploder) explode(add func(any) error, item map[string]any) error {
	v, _ := lookup(item, x.field)
	list, ok := v.([]any)
	if !ok && v != nil {
		return fmt.Errorf("%w: %s must be a list, got %s", ErrInput, x.field, typeName(v))
	}
	base := without(item, x.field)
	if len(list) == 0 && x.keepEmpty {
		return add(base)
	}
	cost := sizeOf(base)
	for _, entry := range list {
		if err := x.run.step(); err != nil {
			return err
		}
		total := cost.plus(sizeOf(entry))
		if err := x.run.budget.spend(total.values, total.text); err != nil {
			return err
		}
		row, err := x.row(base, entry)
		if err != nil {
			return err
		}
		if err := add(row); err != nil {
			return err
		}
	}
	return nil
}

func (x *exploder) row(base map[string]any, entry any) (map[string]any, error) {
	row := copyOf(base)
	fields, hint := map[string]any{x.as: entry}, "as to another name"
	if x.merge {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: merge needs objects in %s, got %s", ErrInput, x.field, typeName(entry))
		}
		fields, hint = m, "prefix"
	}
	for name, v := range fields {
		if x.merge {
			name = x.prefix + name
		}
		if _, exists := row[name]; exists {
			return nil, fmt.Errorf("%w: the item already has a field %s: set %s", ErrInput, name, hint)
		}
		row[name] = v
	}
	return row, nil
}

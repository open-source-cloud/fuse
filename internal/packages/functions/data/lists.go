package data

import (
	"bytes"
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
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		param("by", typeList, "Fields to sort by, first one first: a field name, or {field, order} with order asc (default) or desc. Not needed when the items are plain values", nil),
		param("order", typeString, "asc (default) or desc, for the fields in by that do not set their own", orderAsc),
	}, []workflow.ParameterSchema{itemsOutput, countOutput})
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
	items, err := r.list("items")
	if err != nil {
		return nil, err
	}
	fields, err := r.sortFields()
	if err != nil {
		return nil, err
	}
	type row struct {
		item any
		keys []sortKey
	}
	// The root collation orders accented letters next to the plain ones: Agua, Água, Bola.
	collator := collate.New(language.Und)
	var buf collate.Buffer
	rows := make([]row, len(items))
	for i, item := range items {
		if err := r.step(); err != nil {
			return nil, err
		}
		keys := make([]sortKey, len(fields))
		for j, f := range fields {
			v := item
			if f.field != "" {
				v, _ = lookup(item, f.field)
			}
			keys[j] = newSortKey(v, collator, &buf)
			buf.Reset()
		}
		rows[i] = row{item: item, keys: keys}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		for j, f := range fields {
			if c := compareKeys(a.keys[j], b.keys[j], f.desc); c != 0 {
				return c
			}
		}
		return 0
	})
	out := make([]any, len(rows))
	for i := range rows {
		out[i] = rows[i].item
	}
	return map[string]any{"items": out, "count": len(out)}, nil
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
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		param("by", "[]string", "Fields that make an item the same as another. Default: the whole item", nil),
		param("keep", typeString, "Which of the repeated items stays: first (default) or last", keepFirst),
	}, []workflow.ParameterSchema{
		itemsOutput, countOutput,
		param("duplicates", typeList, "Items left out", nil),
		param("duplicateCount", typeInt, "Number of items left out", nil),
	})
}

func uniqueItems(r *run) (map[string]any, error) {
	items, err := r.list("items")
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
	chosen := make(map[string]int, len(items)) // key to the index of the item that stays
	keys := make([]string, len(items))
	for i, item := range items {
		if err := r.step(); err != nil {
			return nil, err
		}
		if by == nil {
			keys[i] = keyOf(item)
		} else {
			keys[i], _ = fieldsKey(item, by)
		}
		if _, seen := chosen[keys[i]]; !seen || keep == keepLast {
			chosen[keys[i]] = i
		}
	}
	out := make([]any, 0, len(chosen))
	duplicates := []any{}
	for i, item := range items {
		if chosen[keys[i]] == i {
			out = append(out, item)
		} else {
			duplicates = append(duplicates, item)
		}
	}
	return map[string]any{
		"items": out, "count": len(out),
		"duplicates": duplicates, "duplicateCount": len(duplicates),
	}, nil
}

func explodeMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		required("field", typeString, "Field that holds the list, e.g. products or order.products"),
		param("as", typeString, "Name of the field that receives each entry of the list. Default: the last part of field", nil),
		param("merge", typeBool, "Put the fields of each entry directly on the new item, instead of under as. An entry field with the name of an existing one fails unless prefix is set", false),
		param("prefix", typeString, "With merge: text added before the name of each entry field, e.g. product_", nil),
		param("keepEmpty", typeBool, "Keep items whose list is empty or missing, without an entry", false),
	}, []workflow.ParameterSchema{itemsOutput, countOutput})
}

type exploder struct {
	run       *run
	field, as string
	prefix    string
	merge     bool
	keepEmpty bool
}

func explodeItems(r *run) (map[string]any, error) {
	items, err := r.objects("items")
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
	out := []any{}
	for i, item := range items {
		if out, err = x.explode(out, item); err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
	}
	return map[string]any{"items": out, "count": len(out)}, nil
}

func (x *exploder) explode(out []any, item map[string]any) ([]any, error) {
	v, _ := lookup(item, x.field)
	list, ok := v.([]any)
	if !ok && v != nil {
		return nil, fmt.Errorf("%w: %s must be a list, got %s", ErrInput, x.field, typeName(v))
	}
	base := without(item, x.field)
	if len(list) == 0 && x.keepEmpty {
		return append(out, base), nil
	}
	cost := sizeOf(base)
	for _, entry := range list {
		if err := x.run.step(); err != nil {
			return nil, err
		}
		total := cost.plus(sizeOf(entry))
		if err := x.run.budget.spend(total.values, total.text); err != nil {
			return nil, err
		}
		row, err := x.row(base, entry)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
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

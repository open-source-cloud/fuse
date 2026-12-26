package data

import (
	"fmt"
	"slices"

	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	joinInner = "inner"
	joinLeft  = "left"
	joinRight = "right"
	joinFull  = "full"
	joinAnti  = "anti"

	defaultRightPrefix = "right_"

	mergeDeep    = "deep"
	mergeShallow = "shallow"
)

func joinMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		param("left", typeList, "First list of objects. Required without leftFile", nil),
		param("right", typeList, "Second list of objects. Required without rightFile", nil),
		param("leftFile", typeObject, "Instead of left: the rowsFile output of an earlier node, of any size", nil),
		param("rightFile", typeObject, "Instead of right: the rowsFile output of an earlier node. This side is held in memory, so give the smaller one", nil),
		required("on", typeList, "Fields that match the two lists: a field name, or {left, right} when the names differ. The text \"1\" and the number 1 do not match: use convert first"),
		param("type", typeString, "Which items to return: inner (default, matches only), left (every left item), right (every right item), full (every item) or anti (left items without a match)", joinInner).OneOf(joinInner, joinLeft, joinRight, joinFull, joinAnti),
		param("rightPrefix", typeString, "Added to the name of right fields that also exist on the left", defaultRightPrefix),
		largeOutput[0], largeOutput[1],
	}, []workflow.ParameterSchema{
		itemsOutput, countOutput, rowsFileOutput,
		param("matched", typeInt, "Left items with at least one match", nil),
		param("leftOnly", typeInt, "Left items without a match", nil),
		param("rightOnly", typeInt, "Right items without a match", nil),
	})
}

// joinOn is the pair of fields two lists are matched on.
type joinOn struct{ left, right []string }

func (r *run) joinOn() (joinOn, error) {
	on := joinOn{}
	v, err := r.value("on")
	if err != nil {
		return on, err
	}
	list, ok := v.([]any)
	if !ok && v != nil {
		list = []any{v}
	}
	for i, entry := range list {
		var left, right string
		switch e := entry.(type) {
		case string:
			left, right = e, e
		case map[string]any:
			left, _ = e["left"].(string)
			right, _ = e["right"].(string)
		}
		if left == "" || right == "" {
			return on, fmt.Errorf("%w: on[%d] must be a field name or {left, right}", ErrInput, i)
		}
		on.left = append(on.left, left)
		on.right = append(on.right, right)
	}
	if len(on.left) == 0 {
		return on, fmt.Errorf("%w: on is required", ErrInput)
	}
	return on, nil
}

// joiner writes joined rows.
type joiner struct {
	run   *run
	names map[string]string // right field to the name it is written as
	add   func(any) error
}

func joinItems(r *run) (map[string]any, error) {
	left, err := r.source("left", "leftFile")
	if err != nil {
		return nil, err
	}
	rightSource, err := r.source("right", "rightFile")
	if err != nil {
		return nil, err
	}
	right, err := r.held(rightSource)
	if err != nil {
		return nil, fmt.Errorf("right: %w", err)
	}
	on, err := r.joinOn()
	if err != nil {
		return nil, err
	}
	kind, err := r.choice("type", joinInner, joinLeft, joinRight, joinFull, joinAnti)
	if err != nil {
		return nil, err
	}
	names, err := r.rightNames(left, right, on)
	if err != nil {
		return nil, err
	}

	index := make(map[string][]int, len(right))
	for i, item := range right {
		if err := r.step(); err != nil {
			return nil, err
		}
		// Like in SQL, a missing or null key matches nothing.
		if key, complete := fieldsKey(item, on.right); complete {
			index[key] = append(index[key], i)
		}
	}
	used := make([]bool, len(right))
	matched, leftOnly, rightOnly := 0, 0, 0
	joinLeftItem := func(j *joiner, item map[string]any) error {
		var matches []int
		if key, complete := fieldsKey(item, on.left); complete {
			matches = index[key]
		}
		if len(matches) == 0 {
			leftOnly++
			if kind == joinLeft || kind == joinFull || kind == joinAnti {
				return j.row(item, nil)
			}
			return nil
		}
		matched++
		for _, m := range matches {
			used[m] = true
			if kind == joinAnti {
				continue
			}
			if err := j.row(item, right[m]); err != nil {
				return err
			}
		}
		return nil
	}
	out, err := r.emit(func(add func(any) error) error {
		j := &joiner{run: r, names: names, add: add}
		if err := left.eachObject(func(_ int, item map[string]any) error { return joinLeftItem(j, item) }); err != nil {
			return err
		}
		for i, item := range right {
			if used[i] {
				continue
			}
			rightOnly++
			if kind != joinRight && kind != joinFull {
				continue
			}
			if err := j.row(nil, item); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out["matched"], out["leftOnly"], out["rightOnly"] = matched, leftOnly, rightOnly
	return out, nil
}

// held reads a whole source of objects into memory.
func (r *run) held(s *source) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(s.items))
	err := s.eachObject(func(_ int, item map[string]any) error {
		cost := sizeOf(item)
		if err := r.hold(cost.values, cost.text); err != nil {
			return err
		}
		out = append(out, item)
		return nil
	})
	return out, err
}

// rightNames decides once, for the whole list, how each right field is written, so every row
// has the same shape even when some items lack a field.
func (r *run) rightNames(left *source, right []map[string]any, on joinOn) (map[string]string, error) {
	prefix, err := r.text("rightPrefix")
	if err != nil {
		return nil, err
	}
	if prefix == "" {
		prefix = defaultRightPrefix
	}
	leftFields, rightFields := map[string]struct{}{}, map[string]struct{}{}
	if err := left.eachObject(func(_ int, item map[string]any) error {
		addFields(leftFields, item)
		return nil
	}); err != nil {
		return nil, err
	}
	for _, item := range right {
		addFields(rightFields, item)
	}
	names := make(map[string]string, len(rightFields))
	for f := range rightFields {
		names[f] = f
		if _, exists := leftFields[f]; !exists || sameKey(on, f) {
			continue
		}
		name := prefix + f
		_, onLeft := leftFields[name]
		_, onRight := rightFields[name]
		if onLeft || onRight {
			return nil, fmt.Errorf("%w: the field %s already exists: set another rightPrefix", ErrInput, name)
		}
		names[f] = name
	}
	return names, nil
}

// sameKey reports whether f is matched under the same name on both sides, so it holds the same
// value and is written once.
func sameKey(on joinOn, f string) bool {
	for i := range on.left {
		if on.left[i] == f && on.right[i] == f {
			return true
		}
	}
	return false
}

func addFields(set map[string]struct{}, item map[string]any) {
	for f := range item {
		set[f] = struct{}{}
	}
}

// row writes one row. It spends from the budget first: keys that repeat on both sides multiply
// rows, so two small lists can give a very large one.
func (j *joiner) row(left, right map[string]any) error {
	if err := j.run.step(); err != nil {
		return err
	}
	cost := sizeOf(left).plus(sizeOf(right))
	if err := j.run.budget.spend(cost.values, cost.text); err != nil {
		return err
	}
	row := make(map[string]any, len(left)+len(right))
	for f, v := range left {
		row[f] = v
	}
	for f, v := range right {
		row[j.names[f]] = v
	}
	return j.add(row)
}

func compareMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		required("before", typeList, "The list as it was"),
		required("after", typeList, "The list as it is now"),
		required("by", "[]string", "Fields that identify an item, e.g. id. Each item must have its own"),
		param("fields", "[]string", "Fields to compare. Default: every field", nil),
	}, []workflow.ParameterSchema{
		param("added", typeList, "Items only in after", nil),
		param("removed", typeList, "Items only in before", nil),
		param("changed", typeList, "Items in both with a difference, as {before, after, fields}, where fields lists the names that differ", nil),
		param("addedCount", typeInt, "Number of added items", nil),
		param("removedCount", typeInt, "Number of removed items", nil),
		param("changedCount", typeInt, "Number of changed items", nil),
		param("sameCount", typeInt, "Number of items without a difference", nil),
	})
}

func compareItems(r *run) (map[string]any, error) {
	before, err := r.objects("before")
	if err != nil {
		return nil, err
	}
	after, err := r.objects("after")
	if err != nil {
		return nil, err
	}
	by, err := r.names("by")
	if err != nil {
		return nil, err
	}
	if len(by) == 0 {
		return nil, fmt.Errorf("%w: by is required", ErrInput)
	}
	fields, err := r.names("fields")
	if err != nil {
		return nil, err
	}
	old, err := r.byKey("before", before, by)
	if err != nil {
		return nil, err
	}
	current, err := r.byKey("after", after, by)
	if err != nil {
		return nil, err
	}

	added, removed, changed, same := []any{}, []any{}, []any{}, 0
	for _, item := range after {
		if err := r.step(); err != nil {
			return nil, err
		}
		key, _ := fieldsKey(item, by)
		previous, found := old[key]
		if !found {
			added = append(added, item)
			continue
		}
		if diff := differences(previous, item, fields); len(diff) > 0 {
			changed = append(changed, map[string]any{"before": previous, "after": item, "fields": diff})
		} else {
			same++
		}
	}
	for _, item := range before {
		key, _ := fieldsKey(item, by)
		if _, found := current[key]; !found {
			removed = append(removed, item)
		}
	}
	return map[string]any{
		"added": added, "removed": removed, "changed": changed,
		"addedCount": len(added), "removedCount": len(removed), "changedCount": len(changed), "sameCount": same,
	}, nil
}

func (r *run) byKey(name string, items []map[string]any, by []string) (map[string]map[string]any, error) {
	out := make(map[string]map[string]any, len(items))
	for i, item := range items {
		if err := r.step(); err != nil {
			return nil, err
		}
		key, complete := fieldsKey(item, by)
		if !complete {
			return nil, fmt.Errorf("%w: %s[%d] has no value in %v", ErrInput, name, i, by)
		}
		if _, repeated := out[key]; repeated {
			return nil, fmt.Errorf("%w: %s[%d] has the same %v as another item: use unique first", ErrInput, name, i, by)
		}
		out[key] = item
	}
	return out, nil
}

// differences lists the fields that differ. A missing field and a null one are the same.
func differences(before, after map[string]any, fields []string) []any {
	if fields == nil {
		fields = sortedKeys(before)
		for _, f := range sortedKeys(after) {
			if _, found := before[f]; !found {
				fields = append(fields, f)
			}
		}
		slices.Sort(fields)
	}
	diff := []any{}
	for _, f := range fields {
		x, _ := lookup(before, f)
		y, _ := lookup(after, f)
		if keyOf(x) != keyOf(y) {
			diff = append(diff, f)
		}
	}
	return diff
}

func concatMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		param("first", typeList, "First list", nil),
		param("second", typeList, "Second list, added after the first", nil),
		param("lists", typeList, "Instead of first and second: a list of lists, e.g. the results of system/foreach", nil),
		param("rowsFiles", typeList, "Instead of lists: a list of rowsFile outputs, to put large sets of rows one after the other", nil),
		largeOutput[0], largeOutput[1],
	}, []workflow.ParameterSchema{itemsOutput, countOutput, rowsFileOutput})
}

func concatItems(r *run) (map[string]any, error) {
	if given := r.input.Get("rowsFiles"); given != nil {
		return r.concatFiles(given)
	}
	inputs, err := r.pair("first", "second", "lists")
	if err != nil {
		return nil, err
	}
	all := &source{run: r, name: "lists"}
	for i, v := range inputs {
		if v == nil { // a branch that returned nothing
			continue
		}
		l, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: entry %d must be a list, got %s", ErrInput, i, typeName(v))
		}
		all.items = append(all.items, l...)
	}
	return r.copied(all)
}

func (r *run) concatFiles(given any) (map[string]any, error) {
	list, ok := given.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: rowsFiles must be a list", ErrInput)
	}
	all := &source{run: r, name: "lists"}
	for i, v := range list {
		ref, err := rowfile.ParseRef(v)
		if err != nil {
			return nil, fmt.Errorf("rowsFiles[%d]: %w", i, err)
		}
		all.refs = append(all.refs, ref)
	}
	return r.copied(all)
}

func (r *run) copied(s *source) (map[string]any, error) {
	return r.emit(func(add func(any) error) error {
		return s.each(func(_ int, item any) error { return add(item) })
	})
}

func mergeMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		param("first", typeObject, "First object", nil),
		param("second", typeObject, "Second object. Its fields win over those of the first", nil),
		param("objects", typeList, "Instead of first and second: a list of objects, where later ones win", nil),
		param("mode", typeString, "deep (default) also merges objects inside objects, shallow replaces them. Lists are always replaced", mergeDeep).OneOf(mergeDeep, mergeShallow),
		param("skipNull", typeBool, "Ignore null fields, so they do not erase an earlier value", false),
	}, []workflow.ParameterSchema{param("result", typeObject, "The merged object", nil)})
}

func mergeObjects(r *run) (map[string]any, error) {
	inputs, err := r.pair("first", "second", "objects")
	if err != nil {
		return nil, err
	}
	mode, err := r.choice("mode", mergeDeep, mergeShallow)
	if err != nil {
		return nil, err
	}
	skipNull, err := r.flag("skipNull", false)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for i, v := range inputs {
		if v == nil {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: entry %d must be an object, got %s", ErrInput, i, typeName(v))
		}
		if err := r.step(); err != nil {
			return nil, err
		}
		mergeInto(out, m, mode == mergeDeep, skipNull)
	}
	return map[string]any{"result": out}, nil
}

// mergeInto writes src over dst. Both are copies made by clean, so they can be changed.
func mergeInto(dst, src map[string]any, deep, skipNull bool) {
	for k, v := range src {
		if v == nil && skipNull {
			continue
		}
		inner, isObject := v.(map[string]any)
		if current, ok := dst[k].(map[string]any); ok && isObject && deep {
			mergeInto(current, inner, deep, skipNull)
			continue
		}
		dst[k] = v
	}
}

// pair reads what concat and merge work on: two named inputs, or one list with any number.
func (r *run) pair(first, second, list string) ([]any, error) {
	a, err := r.value(first)
	if err != nil {
		return nil, err
	}
	b, err := r.value(second)
	if err != nil {
		return nil, err
	}
	all, err := r.value(list)
	if err != nil {
		return nil, err
	}
	if all == nil {
		if a == nil && b == nil {
			return nil, fmt.Errorf("%w: set %s and %s, or %s", ErrInput, first, second, list)
		}
		return []any{a, b}, nil
	}
	if a != nil || b != nil {
		return nil, fmt.Errorf("%w: set %s and %s, or %s, not both", ErrInput, first, second, list)
	}
	l, ok := all.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s must be a list, got %s", ErrInput, list, typeName(all))
	}
	return l, nil
}

package data

import (
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func mapMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		param("fields", typeObject, "Fields of the new item, as {name: expression}. Expressions read item, index and values, e.g. {\"total\": \"item.price * item.quantity\"}", nil),
		param("expression", typeString, "Instead of fields: one expression whose result is the new item, e.g. item.email", nil),
		param("keep", typeBool, "With fields: keep the item's other fields. Set false to return only the fields listed", true),
		valuesParam,
		onErrorParam,
	}, append([]workflow.ParameterSchema{itemsOutput, countOutput}, errorsOutput...))
}

func mapItems(r *run) (map[string]any, error) {
	items, err := r.list("items")
	if err != nil {
		return nil, err
	}
	keep, err := r.flag("keep", true)
	if err != nil {
		return nil, err
	}
	shape, err := r.shape(itemEnv)
	if err != nil {
		return nil, err
	}
	return r.each(items, func(env map[string]any) (any, bool, error) {
		var base map[string]any
		if keep && shape.single == nil {
			m, ok := env["item"].(map[string]any)
			if !ok {
				return nil, false, fmt.Errorf("%w: the item must be an object to keep its fields, got %s", ErrInput, typeName(env["item"]))
			}
			base = m
		}
		v, err := shape.eval(env, base)
		return v, true, err
	})
}

func filterMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		required("expression", typeString, "Condition on item, index and values. Items where it is true stay, e.g. item.total > 100 and item.status == \"paid\""),
		valuesParam,
		onErrorParam,
	}, append([]workflow.ParameterSchema{
		itemsOutput, countOutput,
		param("rejected", typeList, "Items where the condition is false", nil),
		param("rejectedCount", typeInt, "Number of items where the condition is false", nil),
	}, errorsOutput...))
}

func filterItems(r *run) (map[string]any, error) {
	items, err := r.list("items")
	if err != nil {
		return nil, err
	}
	code, err := r.text("expression")
	if err != nil {
		return nil, err
	}
	condition, err := r.compile("expression", code, itemEnv)
	if err != nil {
		return nil, err
	}
	rejected := []any{}
	output, err := r.each(items, func(env map[string]any) (any, bool, error) {
		v, err := condition.eval(env)
		if err != nil {
			return nil, false, err
		}
		pass, ok := v.(bool)
		if !ok {
			return nil, false, fmt.Errorf("%w: the condition must give true or false, got %s", ErrExpression, typeName(v))
		}
		if !pass {
			rejected = append(rejected, env["item"])
		}
		return env["item"], pass, nil
	})
	if err != nil {
		return nil, err
	}
	output["rejected"] = rejected
	output["rejectedCount"] = len(rejected)
	return output, nil
}

// each calls fn with the variables of every item and collects the values it wants to include.
func (r *run) each(items []any, fn func(env map[string]any) (v any, include bool, err error)) (map[string]any, error) {
	values, err := r.object("values")
	if err != nil {
		return nil, err
	}
	failed, err := r.itemErrors()
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(items))
	for i, item := range items {
		v, include, err := fn(map[string]any{"item": item, "index": i, "values": values})
		if err != nil {
			if err := failed.add(i, err); err != nil {
				return nil, err
			}
			continue
		}
		if include {
			out = append(out, v)
		}
	}
	return failed.output(out), nil
}

func transformMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		required("data", typeAny, "The data to transform: an object, a list or a single value"),
		param("fields", typeObject, "Fields of the result, as {name: expression}. Expressions read data and values, e.g. {\"count\": \"len(data.orders)\"}", nil),
		param("expression", typeString, "Instead of fields: one expression that gives the result, e.g. groupBy(data, .city)", nil),
		valuesParam,
	}, []workflow.ParameterSchema{
		param("result", typeAny, "The result of expression, or an object with one entry per field", nil),
	})
}

func transformData(r *run) (map[string]any, error) {
	data, err := r.value("data")
	if err != nil {
		return nil, err
	}
	values, err := r.object("values")
	if err != nil {
		return nil, err
	}
	shape, err := r.shape(dataEnv)
	if err != nil {
		return nil, err
	}
	result, err := shape.eval(map[string]any{"data": data, "values": values}, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"result": result}, nil
}

func pickMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		itemsParam,
		param("fields", "[]string", "Fields to keep. address.city reads a nested field and is written as city. Default: every field", nil),
		param("omit", "[]string", "Fields to remove, instead of fields", nil),
		param("rename", typeObject, "New names, as {field: newName}", nil),
	}, []workflow.ParameterSchema{itemsOutput, countOutput})
}

// pickField is one field of the result of pick: where it is read and how it is written.
type pickField struct{ from, to string }

func pickFields(r *run) (map[string]any, error) {
	items, err := r.objects("items")
	if err != nil {
		return nil, err
	}
	fields, err := r.names("fields")
	if err != nil {
		return nil, err
	}
	omit, err := r.names("omit")
	if err != nil {
		return nil, err
	}
	rename, err := r.object("rename")
	if err != nil {
		return nil, err
	}
	if fields != nil && omit != nil {
		return nil, fmt.Errorf("%w: set fields or omit, not both", ErrInput)
	}
	if fields == nil && omit == nil && rename == nil {
		return nil, fmt.Errorf("%w: set fields, omit or rename", ErrInput)
	}
	chosen, err := pickList(fields, rename)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(items))
	for i, item := range items {
		if err := r.step(); err != nil {
			return nil, err
		}
		if fields != nil {
			out[i], err = r.picked(item, chosen)
		} else {
			out[i], err = renamed(item, omit, chosen)
		}
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
	}
	return map[string]any{"items": out, "count": len(out)}, nil
}

// pickList resolves the written name of each field and refuses two fields with the same one.
func pickList(fields []string, rename map[string]any) ([]pickField, error) {
	if fields == nil {
		fields = sortedKeys(rename)
	}
	out := make([]pickField, 0, len(fields))
	taken := make(map[string]string, len(fields))
	for _, from := range fields {
		to := lastSegment(from)
		if name, ok := rename[from]; ok {
			if to, ok = name.(string); !ok || to == "" {
				return nil, fmt.Errorf("%w: rename.%s must be a field name", ErrInput, from)
			}
		}
		if other, found := taken[to]; found {
			return nil, fmt.Errorf("%w: %s and %s would both be written as %s: use rename", ErrInput, other, from, to)
		}
		taken[to] = from
		out = append(out, pickField{from: from, to: to})
	}
	return out, nil
}

func (r *run) picked(item map[string]any, fields []pickField) (map[string]any, error) {
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		v, found := lookup(item, f.from)
		if !found {
			continue
		}
		// address and address.city may both be picked, so a value can repeat.
		cost := sizeOf(v)
		if err := r.budget.spend(cost.values, cost.text+len(f.to)); err != nil {
			return nil, err
		}
		out[f.to] = v
	}
	return out, nil
}

func renamed(item map[string]any, omit []string, rename []pickField) (map[string]any, error) {
	out := copyOf(item)
	for _, path := range omit {
		out = without(out, path)
	}
	moved := make(map[string]any, len(rename))
	for _, f := range rename {
		if v, found := lookup(out, f.from); found {
			moved[f.to] = v
			out = without(out, f.from)
		}
	}
	for name, v := range moved {
		if _, exists := out[name]; exists {
			return nil, fmt.Errorf("%w: rename would overwrite the field %s", ErrInput, name)
		}
		out[name] = v
	}
	return out, nil
}

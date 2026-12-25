package data

import (
	"errors"
	"fmt"

	"github.com/expr-lang/expr/types"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxScenarios = 50
	baseScenario = "base"
)

func scenariosMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("values", typeObject, "The assumptions of today, as {name: number}, e.g. {\"price\": 100, \"taxRate\": 0.18}"),
		required("scenarios", typeList, "What could change, as {name, values, changePercent}. values replaces an assumption, and changePercent moves it: {\"name\": \"sales fall\", \"changePercent\": {\"units\": -20}}"),
		required("formulas", typeList, "What to compute, in order, as {as, expression}. Expressions read values, item and the results before them as result, e.g. {\"as\": \"tax\", \"expression\": \"result.revenue * values.taxRate\"}"),
		param("ratios", typeObject, "Figures computed once from the sums of the results, as {name: expression}, e.g. {\"margin\": \"result.profit / result.revenue\"}", nil),
	}, []workflow.ParameterSchema{
		param("items", typeList, "One per scenario, base first, as {scenario, results, difference, differencePercent}. The differences are from base", nil),
		countOutput,
	})
}

// scenarioEnv is what formulas can read.
var scenarioEnv = types.Map{"item": types.Any, "index": types.Int, "values": types.Any, "result": types.Any}

type scenario struct {
	name   string
	values map[string]any
	sums   map[string]float64
}

func scenarios(r *run) (map[string]any, error) {
	all, err := r.scenarioList()
	if err != nil {
		return nil, err
	}
	formulas, err := r.formulas()
	if err != nil {
		return nil, err
	}
	ratios, err := r.fieldExpressions("ratios", scenarioEnv)
	if err != nil {
		return nil, err
	}
	for _, f := range formulas {
		for _, e := range ratios {
			if e.name == f.name {
				return nil, fmt.Errorf("%w: ratios.%s has the name of a formula", ErrInput, e.name)
			}
		}
	}
	each := func(i int, item any) error {
		for _, s := range all {
			if err := s.add(r, formulas, i, item); err != nil {
				return fmt.Errorf("scenario %s, item %d: %w", s.name, i, err)
			}
		}
		return nil
	}
	// Without items the assumptions are the whole model.
	if r.input.Get("items") == nil && r.input.Get("rowsFile") == nil {
		err = each(0, nil)
	} else {
		var items *source
		if items, err = r.itemsSource(); err == nil {
			err = items.each(each)
		}
	}
	if err != nil {
		return nil, err
	}
	rows := make([]any, len(all))
	var base map[string]any
	for i, s := range all {
		results, err := s.results(ratios)
		if err != nil {
			return nil, fmt.Errorf("scenario %s: %w", s.name, err)
		}
		if i == 0 {
			base = results
		}
		rows[i] = compareScenario(s.name, results, base)
	}
	return map[string]any{"items": rows, "count": len(rows)}, nil
}

func (r *run) scenarioList() ([]*scenario, error) {
	base, err := r.object("values")
	if err != nil {
		return nil, err
	}
	for name, v := range base {
		if _, _, err := numberAt(base, name); err != nil || isEmpty(v) {
			return nil, fmt.Errorf("%w: values.%s must be a number", ErrInput, name)
		}
	}
	list, err := r.objects("scenarios")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || len(list) > maxScenarios {
		return nil, fmt.Errorf("%w: scenarios needs from 1 to %d entries", ErrInput, maxScenarios)
	}
	out := []*scenario{{name: baseScenario, values: base, sums: map[string]float64{}}}
	taken := map[string]bool{baseScenario: true}
	for i, entry := range list {
		name, _ := entry["name"].(string)
		if name == "" || taken[name] {
			return nil, fmt.Errorf("%w: scenarios[%d] needs a name of its own, other than base", ErrInput, i)
		}
		taken[name] = true
		values, err := changed(base, entry)
		if err != nil {
			return nil, fmt.Errorf("scenario %s: %w", name, err)
		}
		out = append(out, &scenario{name: name, values: values, sums: map[string]float64{}})
	}
	return out, nil
}

// changed applies the values and changePercent of a scenario. A name that is not in base is most likely
// a typing error, and would silently change nothing.
func changed(base, entry map[string]any) (map[string]any, error) {
	out, touched := copyOf(base), map[string]bool{}
	for _, kind := range []string{"values", "changePercent"} {
		changes, ok := entry[kind].(map[string]any)
		if !ok && entry[kind] != nil {
			return nil, fmt.Errorf("%w: %s must be an object", ErrInput, kind)
		}
		for _, name := range sortedKeys(changes) {
			n, found, err := numberAt(map[string]any{"n": changes[name]}, "n")
			if err != nil || !found {
				return nil, fmt.Errorf("%w: %s.%s must be a number", ErrInput, kind, name)
			}
			if _, exists := base[name]; !exists {
				return nil, fmt.Errorf("%w: %s is not in values", ErrInput, name)
			}
			if touched[name] {
				return nil, fmt.Errorf("%w: %s is in both values and changePercent", ErrInput, name)
			}
			touched[name] = true
			if kind == "changePercent" {
				n = toFloat(base[name]) * (1 + n/100)
			}
			out[name] = n
		}
	}
	if len(touched) == 0 {
		return nil, fmt.Errorf("%w: nothing changes: set values or changePercent", ErrInput)
	}
	return out, nil
}

func (r *run) formulas() ([]*expression, error) {
	list, err := r.objects("formulas")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || len(list) > maxExpressions {
		return nil, fmt.Errorf("%w: formulas needs from 1 to %d entries", ErrInput, maxExpressions)
	}
	out, taken := make([]*expression, len(list)), map[string]bool{}
	for i, entry := range list {
		as, _ := entry["as"].(string)
		code, _ := entry["expression"].(string)
		if as == "" || taken[as] {
			return nil, fmt.Errorf("%w: formulas[%d] needs a name of its own in as", ErrInput, i)
		}
		taken[as] = true
		if out[i], err = r.compile(as, code, scenarioEnv); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// add computes the formulas for one item and adds them to the sums.
func (s *scenario) add(r *run, formulas []*expression, i int, item any) error {
	result := make(map[string]any, len(formulas))
	env := map[string]any{"item": item, "index": i, "values": s.values, "result": result}
	for _, f := range formulas {
		r.budget = newBudget() // only numbers are kept
		v, err := f.eval(env)
		if err != nil {
			return err
		}
		n, found, err := numberAt(map[string]any{f.name: v}, f.name)
		if err != nil || !found {
			return fmt.Errorf("%w %s must give a number, got %s", ErrExpression, f.name, typeName(v))
		}
		result[f.name] = n
		s.sums[f.name] += n
	}
	return nil
}

func (s *scenario) results(ratios []*expression) (map[string]any, error) {
	sums := make(map[string]any, len(s.sums))
	for name, n := range s.sums {
		sums[name] = n
	}
	out := copyOf(sums)
	for _, e := range ratios {
		v, err := e.eval(map[string]any{"item": nil, "index": 0, "values": s.values, "result": sums})
		if errors.Is(err, ErrNotFinite) {
			v, err = nil, nil // such as a margin without revenue
		}
		if err != nil {
			return nil, err
		}
		out[e.name] = v
	}
	return out, nil
}

func compareScenario(name string, results, base map[string]any) map[string]any {
	shown, difference, percent := map[string]any{}, map[string]any{}, map[string]any{}
	for field, v := range results {
		n, found, err := numberAt(results, field)
		if err != nil || !found {
			shown[field], difference[field], percent[field] = v, nil, nil
			continue
		}
		shown[field] = tidy(n)
		difference[field], percent[field] = nil, nil
		if before, ok, err := numberAt(base, field); err == nil && ok {
			difference[field] = tidy(n - before)
			percent[field] = percentOf(n-before, max(before, -before))
		}
	}
	return map[string]any{"scenario": name, "results": shown, "difference": difference, "differencePercent": percent}
}

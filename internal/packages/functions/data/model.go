package data

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func dataModelParam() workflow.ParameterSchema {
	return required("dataModel", typeString, "Name of the data model, e.g. customer for its latest version or customer@2 for one version")
}

func validateMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		dataModelParam(),
		param("items", typeList, "A list whose items must each fit the model. Give items or data", nil),
		param("data", typeAny, "One value that must fit the model, usually an object", nil),
		param("shape", typeBool, "First turn flat rows into the objects of the model: address.city goes into address, and text is read as the type of its field. Off by default, so a value of the wrong type is an error", false),
		onErrorParam,
	}, append([]workflow.ParameterSchema{
		itemsOutput, countOutput,
		param("result", typeAny, "With data: the value", nil),
	}, errorsOutput...))
}

func modelMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{dataModelParam()}, []workflow.ParameterSchema{
		param("schema", typeObject, "The JSON Schema of the model, e.g. for the jsonSchema input of ai/extract", nil),
		param("name", typeString, "Name of the model", nil),
		param("version", typeInt, "Version of the model", nil),
	})
}

// models are the functions that use saved data models. The registry may be nil, which has none.
type models struct {
	registry *datamodel.Registry
}

func (m models) load(r *run) (*datamodel.Compiled, error) {
	reference, err := r.text("dataModel")
	if err != nil {
		return nil, err
	}
	if reference == "" {
		return nil, fmt.Errorf("%w: dataModel is required", ErrInput)
	}
	if m.registry == nil {
		return nil, fmt.Errorf("%s: %w", reference, datamodel.ErrNotFound)
	}
	return m.registry.Load(reference)
}

func (m models) validate(r *run) (map[string]any, error) {
	model, err := m.load(r)
	if err != nil {
		return nil, err
	}
	shape, err := r.flag("shape", false)
	if err != nil {
		return nil, err
	}
	check := func(v any) (any, error) {
		if !shape {
			return v, model.Validate(v)
		}
		row, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: only an object can be shaped, got %s", ErrInput, typeName(v))
		}
		return model.Shape(row)
	}
	single := r.input.Get("data")
	if (single == nil) == (r.input.Get("items") == nil) {
		return nil, fmt.Errorf("%w: give either items or data", ErrInput)
	}
	if single != nil {
		v, err := r.value("data")
		if err != nil {
			return nil, err
		}
		result, err := check(v)
		if err != nil {
			return nil, fmt.Errorf("data does not fit the data model %s: %w", model.Model.ID, err)
		}
		return map[string]any{"result": result}, nil
	}

	items, err := r.list("items")
	if err != nil {
		return nil, err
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
		v, err := check(item)
		if err != nil {
			if err := failed.add(i, err); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, v)
	}
	return failed.output(map[string]any{"items": out, "count": len(out)}), nil
}

func (m models) describe(r *run) (map[string]any, error) {
	model, err := m.load(r)
	if err != nil {
		return nil, err
	}
	schema, err := model.Document()
	if err != nil {
		return nil, err
	}
	return map[string]any{"schema": schema, "name": model.Model.ID, "version": model.Model.Version}, nil
}

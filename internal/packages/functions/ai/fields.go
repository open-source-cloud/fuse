package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Fields describe the object an ai function asks a model for (ADR-0030). A node author writes them as
// a list of {name, type, description, required}, and may nest them, limit a text to some values or
// name its format.

const (
	// defaultFieldType is the type of a field that does not name one.
	defaultFieldType = "string"
	// maxFieldDepth and maxFieldCount keep the schema within what providers accept.
	maxFieldDepth = 5
	maxFieldCount = 200
)

// Formats of a text field. A decimal is text so an amount keeps the digits it was written with.
const (
	formatDate     = "date"
	formatDateTime = "date-time"
	formatDecimal  = "decimal"
)

// errSchemaInvalid is wrapped by parseFieldList when a field list is malformed.
var errSchemaInvalid = errors.New("invalid field list")

// fieldTypes are the field types a data function accepts.
var fieldTypes = map[string]bool{
	defaultFieldType: true, "int": true, "float": true, "bool": true, jsonTypeArray: true, jsonTypeMap: true, jsonTypeObject: true, "any": true,
}

// fieldFormats describes each format to the model.
var fieldFormats = map[string]string{
	formatDate:     "Format: YYYY-MM-DD.",
	formatDateTime: "Format: RFC 3339, for example 2026-01-31T14:05:00-03:00.",
	formatDecimal:  "Format: digits with a dot before the decimals and no thousands separator, for example 1234.50.",
}

var decimalPattern = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// field is one field of a structured output.
type field struct {
	workflow.ParameterSchema
	// Fields are the fields of an object, or of each object of an array.
	Fields []field `json:"fields"`
	// Items is the type of each value of an array without Fields.
	Items string `json:"items"`
	// Enum lists the values a text may have.
	Enum []string `json:"enum"`
	// Format is the format of a text: date, date-time or decimal.
	Format string `json:"format"`
}

// parseOutputSchema reads the optional `outputSchema` input. Absent or unreadable returns nil, which
// means free-form output.
func parseOutputSchema(input *workflow.FunctionInput) []field {
	fields, err := decodeFields(input.GetAnySliceOrDefault("outputSchema", nil))
	if err != nil {
		return nil
	}
	return fields
}

// parseFieldList reads the fields from input[key]. Unlike parseOutputSchema it reports what is wrong,
// because the list is the whole point of the node.
func parseFieldList(input *workflow.FunctionInput, key string) ([]field, error) {
	raw := input.GetAnySliceOrDefault(key, nil)
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: %s must be a non-empty list of fields", errSchemaInvalid, key)
	}
	fields, err := decodeFields(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errSchemaInvalid, key, err)
	}
	total := 0
	if err := checkFields(fields, key, 1, &total); err != nil {
		return nil, fmt.Errorf("%w: %w", errSchemaInvalid, err)
	}
	return fields, nil
}

func decodeFields(raw []any) ([]field, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var fields []field
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

// checkFields validates a list of fields and fills in the defaults.
func checkFields(fields []field, path string, depth int, total *int) error {
	if depth > maxFieldDepth {
		return fmt.Errorf("%s is nested deeper than %d levels", path, maxFieldDepth)
	}
	if *total += len(fields); *total > maxFieldCount {
		return fmt.Errorf("more than %d fields", maxFieldCount)
	}
	seen := make(map[string]bool, len(fields))
	for i := range fields {
		f := &fields[i]
		f.Name = strings.TrimSpace(f.Name)
		if f.Name == "" {
			return fmt.Errorf("%s[%d] has no name", path, i)
		}
		if seen[f.Name] {
			return fmt.Errorf("%s has field %q twice", path, f.Name)
		}
		seen[f.Name] = true
		if f.Type == "" {
			f.Type = defaultFieldType
		}
		if err := f.check(); err != nil {
			return err
		}
		if len(f.Fields) == 0 {
			continue
		}
		if err := checkFields(f.Fields, path+"."+f.Name, depth+1, total); err != nil {
			return err
		}
	}
	return nil
}

// check validates what a field says about its own values.
func (f *field) check() error {
	isArray := f.Type == jsonTypeArray
	isObject := f.Type == jsonTypeObject || f.Type == jsonTypeMap
	switch {
	case !fieldTypes[f.Type]:
		return fmt.Errorf("field %q has unknown type %q", f.Name, f.Type)
	case len(f.Fields) > 0 && !isArray && !isObject:
		return fmt.Errorf("field %q has fields but its type is %s, not object or array", f.Name, f.Type)
	case f.Items != "" && !isArray:
		return fmt.Errorf("field %q has items but its type is %s, not array", f.Name, f.Type)
	case f.Items != "" && len(f.Fields) > 0:
		return fmt.Errorf("field %q has both items and fields", f.Name)
	case f.Items != "" && !fieldTypes[f.Items]:
		return fmt.Errorf("field %q has unknown items type %q", f.Name, f.Items)
	case (len(f.Enum) > 0 || f.Format != "") && !f.isText():
		return fmt.Errorf("field %q has an enum or a format but is not text", f.Name)
	case f.Format != "" && fieldFormats[f.Format] == "":
		return fmt.Errorf("field %q has unknown format %q", f.Name, f.Format)
	}
	return nil
}

// isText reports whether the field holds text or a list of texts.
func (f *field) isText() bool {
	return f.Type == defaultFieldType || (f.Type == jsonTypeArray && f.Items == defaultFieldType)
}

// fieldsToJSONSchema renders fields as the JSON Schema of an object.
func fieldsToJSONSchema(fields []field) map[string]any {
	properties := make(map[string]any, len(fields))
	required := make([]string, 0, len(fields))
	for i := range fields {
		f := &fields[i]
		properties[f.Name] = f.jsonSchema()
		if f.Required {
			required = append(required, f.Name)
		}
	}
	schema := map[string]any{"type": jsonTypeObject, "properties": properties}
	if len(required) > 0 {
		sort.Strings(required)
		schema["required"] = required
	}
	return schema
}

func (f *field) jsonSchema() map[string]any {
	var schema map[string]any
	switch {
	case f.Type == jsonTypeArray && len(f.Fields) > 0:
		schema = map[string]any{"type": jsonTypeArray, "items": fieldsToJSONSchema(f.Fields)}
	case f.Type == jsonTypeArray && f.Items != "":
		schema = map[string]any{"type": jsonTypeArray, "items": f.valueSchema(f.Items)}
	case len(f.Fields) > 0:
		schema = fieldsToJSONSchema(f.Fields)
	default:
		schema = f.valueSchema(f.Type)
	}
	description := strings.TrimSpace(f.Description + " " + fieldFormats[f.Format])
	if description != "" {
		schema["description"] = description
	}
	if f.Default != nil {
		schema["default"] = f.Default
	}
	return schema
}

// valueSchema is the schema of a value without fields of its own.
func (f *field) valueSchema(valueType string) map[string]any {
	schema := map[string]any{}
	if valueType != "any" {
		schema["type"] = jsonSchemaType(valueType)
	}
	if valueType == jsonTypeArray {
		schema["items"] = map[string]any{} // OpenAI rejects an array without items.
	}
	if len(f.Enum) > 0 {
		schema["enum"] = f.Enum
	}
	return schema
}

// validateFields checks that obj has the required fields and that every value fits its field. It is a
// guard on what the model wrote, not a full JSON Schema validator. path names the enclosing value.
func validateFields(obj map[string]any, fields []field, path string) error {
	for i := range fields {
		f := &fields[i]
		name := path + f.Name
		v, ok := obj[f.Name]
		if !ok && f.Required {
			return fmt.Errorf("missing required field %q", name)
		}
		if !ok || (v == nil && !f.Required) {
			// An optional field the model could not fill may come back as null.
			continue
		}
		checked, err := f.validate(v, name)
		if err != nil {
			return err
		}
		obj[f.Name] = checked
	}
	return nil
}

// validate checks one value and returns it, with the values of an enum in their configured spelling.
func (f *field) validate(v any, name string) (any, error) {
	if !valueMatchesType(v, f.Type) {
		return nil, fmt.Errorf("field %q has wrong type (want %s)", name, f.Type)
	}
	switch value := v.(type) {
	case []any:
		for i, item := range value {
			checked, err := f.validateItem(item, fmt.Sprintf("%s[%d]", name, i))
			if err != nil {
				return nil, err
			}
			value[i] = checked
		}
		return value, nil
	case map[string]any:
		return value, validateFields(value, f.Fields, name+".")
	case string:
		return f.validateText(value, name)
	default:
		return v, nil
	}
}

func (f *field) validateItem(item any, name string) (any, error) {
	if len(f.Fields) > 0 {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("field %q has wrong type (want object)", name)
		}
		return obj, validateFields(obj, f.Fields, name+".")
	}
	if !valueMatchesType(item, f.Items) {
		return nil, fmt.Errorf("field %q has wrong type (want %s)", name, f.Items)
	}
	if text, ok := item.(string); ok {
		return f.validateText(text, name)
	}
	return item, nil
}

func (f *field) validateText(text, name string) (any, error) {
	if len(f.Enum) > 0 {
		known, found := matchClass(f.Enum, text)
		if !found {
			return nil, fmt.Errorf("field %q must be one of %s", name, strings.Join(f.Enum, ", "))
		}
		return known, nil
	}
	valid := true
	switch f.Format {
	case formatDate:
		_, err := time.Parse(time.DateOnly, text)
		valid = err == nil
	case formatDateTime:
		_, err := time.Parse(time.RFC3339, text)
		valid = err == nil
	case formatDecimal:
		_, parsed := new(big.Rat).SetString(text)
		valid = parsed && decimalPattern.MatchString(text)
	}
	if !valid {
		return nil, fmt.Errorf("field %q is not valid. %s", name, fieldFormats[f.Format])
	}
	return text, nil
}

// valueMatchesType reports whether a JSON-decoded value is compatible with a FUSE schema type.
func valueMatchesType(v any, t string) bool {
	switch t {
	case defaultFieldType:
		_, ok := v.(string)
		return ok
	case "bool":
		_, ok := v.(bool)
		return ok
	case "int", "float":
		_, ok := v.(float64) // JSON numbers decode to float64
		return ok
	case jsonTypeArray:
		_, ok := v.([]any)
		return ok
	case jsonTypeMap, jsonTypeObject:
		_, ok := v.(map[string]any)
		return ok
	default:
		return true
	}
}

// dropNulls removes what the model left null, so a missing value is simply absent downstream.
func dropNulls(obj map[string]any) map[string]any {
	for k, v := range obj {
		switch value := v.(type) {
		case nil:
			delete(obj, k)
		case map[string]any:
			dropNulls(value)
		case []any:
			for _, item := range value {
				if nested, ok := item.(map[string]any); ok {
					dropNulls(nested)
				}
			}
		}
	}
	return obj
}

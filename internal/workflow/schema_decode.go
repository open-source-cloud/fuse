package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	flexibleDurationType = reflect.TypeFor[FlexibleDuration]()
	rawJSONType          = reflect.TypeFor[json.RawMessage]()
)

// decode reads the JSON of a schema. encoding/json stops at the first value of the wrong type and
// ignores unknown fields; this reports all of them, and decodes the rest so it can be checked too.
// It returns nil when the text is not a JSON object.
func (c *schemaChecker) decode(raw []byte) *GraphSchema {
	var syntax json.RawMessage
	if err := json.Unmarshal(raw, &syntax); err != nil {
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) {
			line, column := position(raw, syntaxErr.Offset)
			c.fail(ProblemInvalidJSON, "", "invalid JSON at line %d, column %d: %s", line, column, err)
		} else {
			c.fail(ProblemInvalidJSON, "", "invalid JSON: %s", err)
		}
		return nil
	}

	var tree any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // keeps 1.5 apart from 1, and large integers exact
	if err := decoder.Decode(&tree); err != nil {
		c.fail(ProblemInvalidJSON, "", "invalid JSON: %s", err)
		return nil
	}
	if _, isObject := tree.(map[string]any); !isObject {
		c.fail(ProblemWrongType, "", "a workflow schema must be a JSON object, not %s", jsonKind(tree))
		return nil
	}

	clean, _ := c.checkShape("", reflect.TypeFor[GraphSchema](), tree)
	encoded, err := json.Marshal(clean)
	if err != nil {
		c.fail(ProblemInvalidJSON, "", "invalid JSON: %s", err)
		return nil
	}
	schema := &GraphSchema{}
	if err := json.Unmarshal(encoded, schema); err != nil {
		c.fail(ProblemInvalidJSON, "", "invalid JSON: %s", err)
		return nil
	}
	return schema
}

// position turns the offset of a JSON syntax error into a line and a column, both from 1.
func position(raw []byte, offset int64) (line, column int) {
	before := raw[:min(max(offset-1, 0), int64(len(raw)))]
	return bytes.Count(before, []byte("\n")) + 1, len(before) - bytes.LastIndexByte(before, '\n')
}

// checkShape compares a JSON value with the Go type it is decoded into. It returns the value without
// what does not fit, and false when the value itself does not fit.
func (c *schemaChecker) checkShape(path string, t reflect.Type, value any) (any, bool) {
	if value == nil {
		return nil, true
	}
	switch t {
	case flexibleDurationType:
		return value, c.checkDuration(path, value)
	case rawJSONType:
		return value, true
	}
	switch t.Kind() {
	case reflect.Pointer:
		return c.checkShape(path, t.Elem(), value)
	case reflect.Struct:
		return c.checkObject(path, t, value)
	case reflect.Map:
		return c.checkMap(path, t, value)
	case reflect.Slice:
		return c.checkList(path, t, value)
	default:
		return value, c.checkScalar(path, t, value)
	}
}

func (c *schemaChecker) checkObject(path string, t reflect.Type, value any) (any, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, c.wrongType(path, "an object", value)
	}
	fields := jsonFields(t)
	clean := make(map[string]any, len(object))
	for _, key := range sortedKeys(object) {
		// encoding/json matches field names without regard to case.
		at := slices.IndexFunc(fields, func(f reflect.StructField) bool { return strings.EqualFold(jsonName(f), key) })
		if at < 0 {
			names := make([]string, len(fields))
			for i, f := range fields {
				names[i] = jsonName(f)
			}
			c.warn(ProblemUnknownField, joinPath(path, key), "unknown field %q is ignored; the fields here are %s", key, strings.Join(names, ", "))
			continue
		}
		if kept, fits := c.checkShape(joinPath(path, jsonName(fields[at])), fields[at].Type, object[key]); fits {
			clean[key] = kept
		}
	}
	return clean, true
}

func (c *schemaChecker) checkMap(path string, t reflect.Type, value any) (any, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, c.wrongType(path, "an object", value)
	}
	clean := make(map[string]any, len(object))
	for _, key := range sortedKeys(object) {
		if kept, fits := c.checkShape(joinPath(path, key), t.Elem(), object[key]); fits {
			clean[key] = kept
		}
	}
	return clean, true
}

func (c *schemaChecker) checkList(path string, t reflect.Type, value any) (any, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, c.wrongType(path, "a list", value)
	}
	clean := make([]any, len(list)) // what does not fit stays as null, so the indexes do not move
	for i, item := range list {
		itemPath := path + "[" + strconv.Itoa(i) + "]"
		if item == nil && t.Elem().Kind() == reflect.Pointer {
			c.wrongType(itemPath, "an object", item)
			continue
		}
		if kept, fits := c.checkShape(itemPath, t.Elem(), item); fits {
			clean[i] = kept
		}
	}
	return clean, true
}

func (c *schemaChecker) checkScalar(path string, t reflect.Type, value any) bool {
	switch t.Kind() {
	case reflect.String:
		if _, ok := value.(string); !ok {
			return c.wrongType(path, "a text", value)
		}
	case reflect.Bool:
		if _, ok := value.(bool); !ok {
			return c.wrongType(path, "true or false", value)
		}
	case reflect.Int, reflect.Int64:
		number, ok := value.(json.Number)
		if !ok {
			return c.wrongType(path, "a whole number", value)
		}
		if _, err := strconv.Atoi(number.String()); err != nil {
			c.fail(ProblemWrongType, path, "must be a whole number, not %s", number)
			return false
		}
	case reflect.Float64:
		if _, ok := value.(json.Number); !ok {
			return c.wrongType(path, "a number", value)
		}
	}
	return true
}

func (c *schemaChecker) checkDuration(path string, value any) bool {
	const want = `a duration such as "500ms", "30s" or "5m"`
	switch v := value.(type) {
	case string:
		if _, err := time.ParseDuration(v); err != nil {
			c.fail(ProblemWrongType, path, "must be %s, not %q", want, v)
			return false
		}
		return true
	case json.Number:
		if _, err := v.Int64(); err != nil {
			c.fail(ProblemWrongType, path, "must be %s, or a whole number of nanoseconds, not %s", want, v)
			return false
		}
		return true
	default:
		return c.wrongType(path, want, value)
	}
}

// wrongType reports a value of the wrong JSON type. It returns false, for its callers to return.
func (c *schemaChecker) wrongType(path, want string, value any) bool {
	c.fail(ProblemWrongType, path, "must be %s, not %s", want, jsonKind(value))
	return false
}

func jsonKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "a text"
	case bool:
		return "true or false"
	case json.Number, float64:
		return "a number"
	case []any:
		return "a list"
	default:
		return "an object"
	}
}

func jsonFields(t reflect.Type) []reflect.StructField {
	fields := make([]reflect.StructField, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		switch {
		case f.Anonymous && f.Type.Kind() == reflect.Struct:
			fields = append(fields, jsonFields(f.Type)...)
		case f.IsExported():
			fields = append(fields, f)
		}
	}
	return fields
}

// jsonName is the name of a struct field in JSON.
func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func sortedKeys[V any](object map[string]V) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

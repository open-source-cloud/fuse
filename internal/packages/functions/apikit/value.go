// Package apikit has what packages that declare their functions as calls to a REST API share: reading
// inputs by their declared type, filling addresses and finding values in an answer.
package apikit

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Types of the inputs and outputs of a function
const (
	TypeString  = "string"
	TypeInt     = "int"
	TypeFloat   = "float64"
	TypeBool    = "bool"
	TypeMap     = "map[string]any"
	TypeList    = "[]any"
	TypeStrings = "[]string"
	TypeAny     = "any"
)

// ErrInvalidID is returned for an id that would change the address of a call
var ErrInvalidID = errors.New("invalid value")

var placeholder = regexp.MustCompile(`\{(\w+)(\*?)\}`)

// IsEmpty reports whether an input counts as not given.
func IsEmpty(v any) bool {
	return v == nil || v == ""
}

// Value reads an input as the type its schema declares, so that "5" from a template is sent as 5.
// An input that was not given is nil.
func Value(p workflow.ParameterSchema, input any) (any, error) {
	raw := Reveal(input)
	if IsEmpty(raw) {
		return nil, nil
	}
	text, isText := raw.(string)
	var parsed any
	var err error
	switch p.Type {
	case TypeString:
		if isText {
			return text, nil
		}
		return fmt.Sprint(raw), nil
	case TypeInt:
		parsed, err = integer(raw)
	case TypeFloat:
		parsed = raw
		if isText {
			parsed, err = strconv.ParseFloat(text, 64)
		}
	case TypeBool:
		parsed = raw
		if isText {
			parsed, err = strconv.ParseBool(text)
		}
	case TypeMap, TypeList, TypeStrings:
		return structured(p, raw)
	default:
		return raw, nil
	}
	if err != nil {
		return nil, typeError(p)
	}
	return parsed, nil
}

func typeError(p workflow.ParameterSchema) error {
	return fmt.Errorf("%s must be of type %s", p.Name, p.Type)
}

func integer(raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != math.Trunc(v) {
			return 0, strconv.ErrSyntax
		}
		return int(v), nil
	default:
		return strconv.Atoi(fmt.Sprint(v))
	}
}

// structured checks an object or a list, which may also come as JSON text.
func structured(p workflow.ParameterSchema, raw any) (any, error) {
	if text, ok := raw.(string); ok {
		if json.Unmarshal([]byte(text), &raw) != nil {
			return nil, typeError(p)
		}
	}
	ok := false
	switch raw.(type) {
	case map[string]any, map[string]string:
		ok = p.Type == TypeMap
	case []any, []string, []float64, []map[string]any:
		ok = p.Type != TypeMap
	}
	if !ok {
		return nil, typeError(p)
	}
	return raw, nil
}

// List turns a typed Go list into []any.
func List(v any) ([]any, error) {
	if items, ok := v.([]any); ok {
		return items, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var items []any
	return items, json.Unmarshal(data, &items)
}

// Reveal unwraps the secrets inside a value. A secret would otherwise be sent as its redaction mark.
func Reveal(v any) any {
	switch v := v.(type) {
	case secrets.SecretValue:
		return v.Reveal()
	case map[string]any:
		plain := make(map[string]any, len(v))
		for key, item := range v {
			plain[key] = Reveal(item)
		}
		return plain
	case []any:
		plain := make([]any, len(v))
		for i, item := range v {
			plain[i] = Reveal(item)
		}
		return plain
	default:
		return v
	}
}

// Expand fills {name} with the input of that name as one path segment, and {name*} as several.
func Expand(path string, input func(name string) string) (string, error) {
	var failed error
	expanded := placeholder.ReplaceAllStringFunc(path, func(match string) string {
		parts := placeholder.FindStringSubmatch(match)
		name, value := parts[1], input(parts[1])
		segments := []string{value}
		if parts[2] != "" {
			segments = strings.Split(value, "/")
		}
		for i, segment := range segments {
			switch segment {
			case "":
				failed = fmt.Errorf("%s is required", name)
				if value != "" {
					failed = fmt.Errorf("%s: %w", name, ErrInvalidID)
				}
			case ".", "..":
				failed = fmt.Errorf("%s: %w", name, ErrInvalidID)
			}
			segments[i] = url.PathEscape(segment)
		}
		return strings.Join(segments, "/")
	})
	return expanded, failed
}

// Lookup follows a dotted path of field names and list positions. An empty path is the value itself.
func Lookup(value any, path string) any {
	if path == "" {
		return value
	}
	for _, step := range strings.Split(path, ".") {
		switch v := value.(type) {
		case map[string]any:
			value = v[step]
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(v) {
				return nil
			}
			value = v[i]
		default:
			return nil
		}
	}
	return value
}

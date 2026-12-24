// Package workflow public interfaces, structs and functions for Workflow
package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/store"
)

// ErrNotANumber is returned by GetFloat64Slice for a list with an item that is not a number.
var ErrNotANumber = errors.New("not a number")

// ErrNotAnObject is returned by GetObject for a value that is not an object.
var ErrNotAnObject = errors.New("not an object")

// FunctionInput node input type
type FunctionInput struct {
	store *store.KV
}

// NewFunctionInputWith creates a new FunctionInput initialized with provided data
func NewFunctionInputWith(data map[string]any) (*FunctionInput, error) {
	st, err := store.NewWith(data)
	if err != nil {
		return nil, err
	}
	return &FunctionInput{
		store: st,
	}, nil
}

// Get returns the value for the given key
func (i *FunctionInput) Get(key string) any {
	return i.store.Get(key)
}

// GetStr returns the value for the given key as a string. A resolved secret
// (secrets.SecretValue) is unwrapped to its plaintext here — the one place the
// consuming function obtains the real value; everywhere else it renders as the
// redaction marker.
func (i *FunctionInput) GetStr(key string) string {
	if sv, ok := i.store.Get(key).(secrets.SecretValue); ok {
		return sv.Reveal()
	}
	return i.store.GetStr(key)
}

// GetInt returns the value for a given key as an int
func (i *FunctionInput) GetInt(key string) int {
	return i.store.GetInt(key)
}

// GetIntSlice returns the value for the given key as an int slice
func (i *FunctionInput) GetIntSlice(key string) []int {
	return i.store.GetIntSlice(key)
}

// GetIntSliceOrDefault returns the value of a given key as an int slice or the default value if nil
func (i *FunctionInput) GetIntSliceOrDefault(key string, defaultValue []int) []int {
	value := i.store.GetIntSlice(key)

	if value == nil {
		return defaultValue
	}
	return value
}

// GetMapStr returns the value for the given key as a map[string]string
func (i *FunctionInput) GetMapStr(key string) map[string]string {
	return i.store.GetMapStr(key)
}

// GetFloat64SliceOrDefault returns the value of a given key as a float64 slice, or the default value
// when it is not set or is not a list of numbers. Use GetFloat64Slice to tell the two apart.
func (i *FunctionInput) GetFloat64SliceOrDefault(key string, defaultValue []float64) []float64 {
	value, err := i.GetFloat64Slice(key)
	if err != nil || value == nil {
		return defaultValue
	}
	return value
}

// GetFloat64Slice returns the value of a given key as a float64 slice, nil when it is not set. It
// accepts the forms of GetAnySliceOrDefault, and fails when an item is not a finite number.
func (i *FunctionInput) GetFloat64Slice(key string) ([]float64, error) {
	items := i.GetAnySliceOrDefault(key, nil)
	if items == nil {
		return nil, nil
	}
	numbers := make([]float64, len(items))
	for n, item := range items {
		number, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(item)), 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, fmt.Errorf("%w: item %d of %q is %v", ErrNotANumber, n, key, item)
		}
		numbers[n] = number
	}
	return numbers, nil
}

// GetAnySliceOrDefault returns the value for the given key as a list, or the default value when it is
// not set. A list written as JSON text, which small models do, is read as that list. Any other single
// value becomes a list of one item, so a wrong value reaches the function instead of being lost.
func (i *FunctionInput) GetAnySliceOrDefault(key string, defaultValue []any) []any {
	switch value := i.store.Get(key).(type) {
	case nil:
		return defaultValue
	case []any:
		return value
	case string:
		if strings.TrimSpace(value) == "" {
			return defaultValue
		}
		var items []any
		if err := json.Unmarshal([]byte(value), &items); err == nil && items != nil {
			return items
		}
		return []any{value}
	default:
		rv := reflect.ValueOf(value)
		if rv.Kind() != reflect.Slice {
			return []any{value}
		}
		items := make([]any, rv.Len())
		for n := range items {
			items[n] = rv.Index(n).Interface()
		}
		return items
	}
}

// GetObject returns the value for the given key as an object, nil when it is not set. An object written
// as JSON text is read as that object, and any other value is an error.
func (i *FunctionInput) GetObject(key string) (map[string]any, error) {
	switch value := i.store.Get(key).(type) {
	case nil:
		return nil, nil
	case map[string]any:
		return value, nil
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, nil
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(value), &object); err == nil && object != nil {
			return object, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrNotAnObject, key)
}

// Set sets the value for the given key
func (i *FunctionInput) Set(key string, value any) {
	i.store.Set(key, value)
}

// Raw returns the underlying map of all key-value pairs stored in the FunctionInput.
func (i *FunctionInput) Raw() map[string]any {
	return i.store.Raw()
}

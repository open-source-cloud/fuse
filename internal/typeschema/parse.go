// Package typeschema for types schema
package typeschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// ParseFunc is a function that converts a value to a specific type
type ParseFunc func(typeStr string, val any) (any, error)

// ParseValue converts val (interface{}) to the Go type described by typeStr (e.g., "int", "[]string")
// For array types, it returns a slice of the actual element type, not []any.
//
//nolint:gocyclo
func ParseValue(typeStr string, val any) (any, error) {
	typeStr = strings.TrimSpace(typeStr)

	if strings.HasPrefix(typeStr, "[]") {
		return handleSlice(typeStr, val)
	}

	mapOfTypes := map[string]ParseFunc{
		"string":         handleString,
		"int":            handleInt,
		"float64":        handleFloat,
		"bool":           handleBool,
		"[]byte":         handleByte,
		"map[string]any": handleMapStringAny,
		// Names function metadata uses for the types above, and for values of any type.
		"integer": handleInt,
		"float":   handleFloat,
		"number":  handleFloat,
		"boolean": handleBool,
		"map":     handleObject,
		"object":  handleObject,
		"array":   handleArray,
		"any":     handleAny,
	}

	parseFunc, ok := mapOfTypes[typeStr]
	if !ok {
		return nil, fmt.Errorf("unsupported type: %s", typeStr)
	}

	return parseFunc(typeStr, val)
}

// mapSlice maps a slice type to the actual element type
func handleSlice(typeStr string, val any) (any, error) {
	elemType := typeStr[2:]
	if elemType == "any" && val == nil {
		// A missing value stays missing. It must not become a list with one null.
		return nil, nil
	}
	valSlice := toAnySlice(val)
	if elemType == "any" {
		return valSlice, nil
	}

	// Recursively convert items, then use reflection to create the actual slice type
	samples := make([]reflect.Value, len(valSlice))
	var elemTypeVal reflect.Type
	for i, item := range valSlice {
		casted, err := ParseValue(elemType, item)
		if err != nil {
			return nil, fmt.Errorf("invalid element at index %d: %v", i, err)
		}
		samples[i] = reflect.ValueOf(casted)
		if i == 0 {
			elemTypeVal = samples[0].Type()
		}
	}

	// if elemTypeVal is nil, determine the element type based on the element type
	if elemTypeVal == nil {
		switch elemType {
		case "string":
			elemTypeVal = reflect.TypeOf("")
		case "int":
			elemTypeVal = reflect.TypeOf(0)
		case "float64":
			elemTypeVal = reflect.TypeOf(float64(0))
		case "bool":
			elemTypeVal = reflect.TypeOf(false)
		case "map", "object", "map[string]any":
			elemTypeVal = reflect.TypeOf(map[string]any{})
		default:
			return nil, fmt.Errorf("cannot determine array element type for %q", elemType)
		}
	}

	// create the slice with the element type
	resultSlice := reflect.MakeSlice(reflect.SliceOf(elemTypeVal), len(samples), len(samples))
	for i, v := range samples {
		resultSlice.Index(i).Set(v)
	}

	return resultSlice.Interface(), nil
}

// toAnySlice returns the items of a slice, or val as the only item when it is not one.
func toAnySlice(val any) []any {
	if v, ok := val.([]any); ok {
		return v[:len(v):len(v)] // an append by the caller must not write into this slice
	}
	rv := reflect.ValueOf(val)
	if rv.Kind() != reflect.Slice {
		return []any{val}
	}
	items := make([]any, rv.Len())
	for i := range items {
		items[i] = rv.Index(i).Interface()
	}
	return items
}

// handleAny accepts every value as it is
func handleAny(_ string, val any) (any, error) {
	return val, nil
}

// handleObject accepts every map with text keys, and an object written as JSON text
func handleObject(typeStr string, val any) (any, error) {
	if t := reflect.TypeOf(val); t != nil && t.Kind() == reflect.Map && t.Key().Kind() == reflect.String {
		return val, nil
	}
	return handleMapStringAny(typeStr, val)
}

// handleArray accepts a slice as it is. Unlike a "[]" type it does not wrap other values.
func handleArray(typeStr string, val any) (any, error) {
	if val != nil && reflect.ValueOf(val).Kind() != reflect.Slice {
		return nil, fmt.Errorf("cannot convert %T to %s", val, typeStr)
	}
	return val, nil
}

// mapString maps a string to the actual type
func handleString(_ string, val any) (any, error) {
	switch v := val.(type) {
	case string:
		return v, nil
	case int:
		return strconv.Itoa(v), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(v), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

// mapInt maps an int to the actual type
func handleInt(_ string, val any) (any, error) {
	switch v := val.(type) {
	case int:
		return v, nil
	case int32:
		return int(v), nil
	case int64:
		return int(v), nil
	case float64:
		return int(v), nil
	case float32:
		return int(v), nil
	case string:
		i, err := strconv.Atoi(v)
		if err != nil {
			return nil, err
		}
		return i, nil
	default:
		return nil, errors.New("cannot convert to int")
	}
}

// mapFloat maps a float to the actual type
func handleFloat(_ string, val any) (any, error) {
	switch v := val.(type) {
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case int:
		return float64(v), nil
	case int32:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, err
		}
		return f, nil
	default:
		return nil, errors.New("cannot convert to float64")
	}
}

// mapBool maps a bool to the actual type
func handleBool(_ string, val any) (any, error) {
	switch v := val.(type) {
	case bool:
		return v, nil
	case string:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, err
		}
		return b, nil
	default:
		return nil, errors.New("cannot convert to bool")
	}
}

// mapByte maps a byte to the actual type
func handleByte(typeStr string, val any) (any, error) {
	byteVal, ok := val.([]byte)
	if !ok {
		return nil, fmt.Errorf("cannot convert to %s, expected []byte from %T", typeStr, val)
	}
	switch typeStr {
	case "string":
		return string(byteVal), nil
	case "[]byte":
		return byteVal, nil
	case "map[string]any":
		var mapVal map[string]any
		err := json.Unmarshal(byteVal, &mapVal)
		if err != nil {
			return nil, fmt.Errorf("cannot convert to %s, %w", typeStr, err)
		}
		return mapVal, nil
	default:
		return nil, fmt.Errorf("cannot convert to %s", typeStr)
	}
}

// mapMapStringAny maps a interface{} to a map[string]any
func handleMapStringAny(typeStr string, val any) (any, error) {
	switch v := val.(type) {
	case map[string]any:
		return v, nil
	case string:
		var mapVal map[string]any
		err := json.Unmarshal([]byte(v), &mapVal)
		if err != nil {
			return nil, fmt.Errorf("cannot convert to %s, %w", typeStr, err)
		}
		return mapVal, nil
	case []byte:
		var mapVal map[string]any
		err := json.Unmarshal(v, &mapVal)
		if err != nil {
			return nil, fmt.Errorf("cannot convert to %s, %w", typeStr, err)
		}
		return mapVal, nil
	default:
		return nil, fmt.Errorf("cannot convert to %s", typeStr)
	}
}

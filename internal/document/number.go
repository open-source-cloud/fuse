package document

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

func toFloat(v any) (float64, error) {
	var f float64
	var err error
	switch v := v.(type) {
	case float64:
		f = v
	case float32:
		f = float64(v)
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case json.Number:
		f, err = v.Float64()
	case string:
		f, err = strconv.ParseFloat(v, 64)
	default:
		return 0, fmt.Errorf("%v (%T) is not a number", v, v)
	}
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("%v is not a number", v)
	}
	return f, nil
}

// plainNumber writes a number the way it is usually read, never as 1.5e+06
func plainNumber(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

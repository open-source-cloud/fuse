package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const defaultBackground = "#000000"

// Ways to fit a picture in a frame of another shape
const (
	fitCrop = "crop"
	fitPad  = "pad"
	fitBlur = "blur"
)

var fits = []string{fitCrop, fitPad, fitBlur}

var (
	errNotNumber = errors.New("must be a number")
	errColor     = errors.New("must be a color such as #1a2b3c")
	errOutput    = errors.New("output is required")
)

// seconds is a number that a model or a template may write as text.
type seconds float64

// UnmarshalJSON reads 2.5 and "2.5".
func (s *seconds) UnmarshalJSON(data []byte) error {
	n, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(data), `"`)), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return fmt.Errorf("%w, not %s", errNotNumber, data)
	}
	*s = seconds(n)
	return nil
}

// decode reads an object of the input. A field it does not know is an error, because a typo such
// as "durations" would otherwise change the video without a word.
func decode(value, into any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// decodeList is decode for a list, which a small model may write as JSON text.
func decodeList(value, into any) error {
	if text, ok := value.(string); ok {
		value = json.RawMessage(text)
	}
	return decode(value, into)
}

// optional reads a number input, or returns def when it is not set.
func optional(input *workflow.FunctionInput, key string, def, low, high float64) (float64, error) {
	value := input.Get(key)
	if value == nil || value == "" {
		return def, nil
	}
	var n seconds
	if err := decode(value, &n); err != nil {
		return 0, fmt.Errorf("%s %w", key, errNotNumber)
	}
	return inRange(key, float64(n), low, high)
}

func inRange(key string, n, low, high float64) (float64, error) {
	if n < low || n > high {
		return 0, fmt.Errorf("%s must be from %v to %v", key, low, high)
	}
	return n, nil
}

// choice reads an input that is one of a few words. The first is the default.
func choice(key, value string, options []string) (string, error) {
	if value == "" {
		return options[0], nil
	}
	if !slices.Contains(options, value) {
		return "", fmt.Errorf("%s must be one of %s", key, strings.Join(options, ", "))
	}
	return value, nil
}

var colorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// colorOf reads a color and returns its six digits.
func colorOf(key, value, def string) (string, error) {
	if value == "" {
		value = def
	}
	if !colorPattern.MatchString(value) {
		return "", fmt.Errorf("%s %w", key, errColor)
	}
	return value[1:], nil
}

// outputInput reads the key to write to and its extension, which decides the format.
func outputInput(input *workflow.FunctionInput, extensions ...string) (key, ext string, err error) {
	key = strings.TrimSpace(input.GetStr("output"))
	if key == "" {
		return "", "", errOutput
	}
	ext = strings.ToLower(path.Ext(key))
	if !slices.Contains(extensions, ext) {
		return "", "", fmt.Errorf("output must end with %s", strings.Join(extensions, ", "))
	}
	return key, ext, nil
}

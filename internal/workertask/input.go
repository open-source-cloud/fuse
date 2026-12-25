package workertask

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// ErrSecretWithoutSource is returned for a secret value that the engine could not read again when a
// worker takes the task.
var ErrSecretWithoutSource = errors.New("a secret of this input cannot be sent to a worker, because the engine does not know where it came from")

// Input is the input of a task as it is stored: without the values of its secrets, only where they
// come from. They are read when a worker takes the task.
type Input struct {
	Values  map[string]any `json:"values"`
	Secrets []SecretInput  `json:"secrets,omitempty"`
	// StepKey is the key of the step. Tasks stored by older versions do not have it.
	StepKey string `json:"stepKey,omitempty"`
}

// SecretInput is one secret of an input.
type SecretInput struct {
	// Path leads to the value through objects and lists. The position in a list is written as text.
	Path []string    `json:"path"`
	Ref  secrets.Ref `json:"ref"`
}

// NewInput takes the secrets out of values, which it does not change.
func NewInput(values map[string]any) (*Input, error) {
	in := &Input{}
	stored, err := in.strip(values, nil)
	if err != nil {
		return nil, err
	}
	in.Values, _ = stored.(map[string]any)
	return in, nil
}

func (in *Input) strip(value any, path []string) (any, error) {
	switch v := value.(type) {
	case secrets.SecretValue:
		ref, known := v.Ref()
		if !known {
			return nil, fmt.Errorf("input %q: %w", path, ErrSecretWithoutSource)
		}
		in.Secrets = append(in.Secrets, SecretInput{Path: slices.Clone(path), Ref: ref})
		return nil, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for _, key := range slices.Sorted(maps.Keys(v)) {
			stripped, err := in.strip(v[key], append(path, key))
			if err != nil {
				return nil, err
			}
			out[key] = stripped
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i := range v {
			stripped, err := in.strip(v[i], append(path, strconv.Itoa(i)))
			if err != nil {
				return nil, err
			}
			out[i] = stripped
		}
		return out, nil
	default:
		return value, nil
	}
}

// Reveal puts the values of the secrets in place and returns the input for the worker.
func (in *Input) Reveal(read func(name string) (string, error)) (map[string]any, error) {
	for _, secret := range in.Secrets {
		value, err := secret.Ref.Read(read)
		if err != nil {
			return nil, err
		}
		if !set(in.Values, secret.Path, value) {
			return nil, fmt.Errorf("the stored input has no place for the secret %q", secret.Path)
		}
	}
	if in.Values == nil {
		return map[string]any{}, nil
	}
	return in.Values, nil
}

func set(container any, path []string, value string) bool {
	if len(path) == 0 {
		return false
	}
	switch c := container.(type) {
	case map[string]any:
		if len(path) == 1 {
			c[path[0]] = value
			return true
		}
		return set(c[path[0]], path[1:], value)
	case []any:
		i, err := strconv.Atoi(path[0])
		if err != nil || i < 0 || i >= len(c) {
			return false
		}
		if len(path) == 1 {
			c[i] = value
			return true
		}
		return set(c[i], path[1:], value)
	default:
		return false
	}
}

// Has reports whether text is one of the values of the input, at any depth. The secrets do not count.
func (in *Input) Has(text string) bool { return has(in.Values, text) }

func has(value any, text string) bool {
	switch v := value.(type) {
	case string:
		return v == text
	case map[string]any:
		for _, item := range v {
			if has(item, text) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, func(item any) bool { return has(item, text) })
	}
	return false
}

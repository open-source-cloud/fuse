package workflow

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/pkg/strutil"
)

const (
	// maxRunMetadata is the most values one run can keep.
	maxRunMetadata = 10
	// MaxRunMetadataValue is the most characters of a value that are kept.
	MaxRunMetadataValue = 255
)

// ErrInvalidRunMetadata is returned when the runMetadata of a schema cannot be used.
var ErrInvalidRunMetadata = errors.New("invalid run metadata")

var (
	runMetadataName       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	runMetadataExpression = regexp.MustCompile(`{{(.*?)}}`)
)

// IsRunMetadataName reports whether a value of a run can have this name.
func IsRunMetadataName(name string) bool { return runMetadataName.MatchString(name) }

// CheckRunMetadata refuses values that no run could keep.
func (f *GraphSchema) CheckRunMetadata() error {
	if len(f.RunMetadata) > maxRunMetadata {
		return fmt.Errorf("%w: at most %d values", ErrInvalidRunMetadata, maxRunMetadata)
	}
	for _, name := range sortedKeys(f.RunMetadata) {
		if !IsRunMetadataName(name) {
			return fmt.Errorf("%w: the name %q must start with a letter and have up to 64 letters, digits, - and _", ErrInvalidRunMetadata, name)
		}
		for _, match := range runMetadataExpression.FindAllStringSubmatch(f.RunMetadata[name], -1) {
			if _, err := compileOnInput(strings.TrimSpace(match[1])); err != nil {
				return fmt.Errorf("%w: %s: %w", ErrInvalidRunMetadata, name, err)
			}
		}
	}
	return nil
}

// runMetadataOf returns the values a run with this input keeps. A value that is empty or cannot be
// evaluated is left out, and the errors say why: it must not stop the run.
func (f *GraphSchema) runMetadataOf(input map[string]any) (map[string]string, error) {
	if len(f.RunMetadata) == 0 {
		return nil, nil
	}
	values := make(map[string]string, len(f.RunMetadata))
	var problems []error
	for _, name := range sortedKeys(f.RunMetadata) {
		var failed error
		value := runMetadataExpression.ReplaceAllStringFunc(f.RunMetadata[name], func(match string) string {
			text, err := evaluateOnInput(strings.TrimSpace(match[2:len(match)-2]), input)
			failed = errors.Join(failed, err)
			return text
		})
		if failed != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, failed))
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			values[name] = strutil.FirstRunes(value, MaxRunMetadataValue)
		}
	}
	return values, errors.Join(problems...)
}

// SetRunMetadata works out what the run keeps from its trigger input (ADR-0098). Accept calls it.
func (w *Workflow) SetRunMetadata(input map[string]any) {
	schema := w.graph.Schema()
	values, err := schema.runMetadataOf(input)
	if err != nil {
		log.Warn().Err(err).Str("workflowId", w.id.String()).Msg("some metadata of the run was left out")
	}
	w.runMetadata = values
}

// RunMetadata returns what the run keeps, by name. It is only set on a workflow that was just
// accepted: a saved one has it in the repository.
func (w *Workflow) RunMetadata() map[string]string { return w.runMetadata }

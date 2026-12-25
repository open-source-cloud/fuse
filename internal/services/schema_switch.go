package services

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

const maxDisableReason = 500

var (
	// ErrSchemaDisabled is returned for a new execution of a workflow that is turned off.
	ErrSchemaDisabled = errors.New("the workflow is turned off")
	// ErrInvalidDisableReason is returned for a reason that is too long.
	ErrInvalidDisableReason = fmt.Errorf("reason has more than %d characters", maxDisableReason)
)

type (
	// SchemaInUseError refuses to delete a workflow that others start.
	SchemaInUseError struct {
		SchemaID string
		UsedBy   []string
	}

	// SchemaState says whether a workflow is on, and which others start it.
	SchemaState struct {
		SchemaID string
		Disabled *workflow.Disabled // nil when it is on
		UsedBy   []string
	}

	// SchemaSwitch turns workflows off and on, and deletes them (ADR-0093). Executions that exist
	// already go on in every case.
	SchemaSwitch interface {
		// Disable refuses new executions until Enable. It changes nothing when the workflow is off.
		Disable(schemaID, reason string) (*SchemaState, error)
		// Enable accepts new executions again. A schedule goes on from now, without what it missed.
		Enable(schemaID string) (*SchemaState, error)
		// Delete removes the workflow and keeps its versions. It returns a SchemaInUseError when
		// others start it, unless force is set.
		Delete(schemaID string, force bool) error
	}

	schemaSwitch struct {
		graphs    repositories.GraphRepository
		schedules repositories.ScheduleRepository
		now       func() time.Time
	}
)

func (e *SchemaInUseError) Error() string {
	return fmt.Sprintf("workflow %s is started by %s", e.SchemaID, strings.Join(e.UsedBy, ", "))
}

// NewSchemaSwitch creates a SchemaSwitch.
func NewSchemaSwitch(graphs repositories.GraphRepository, schedules repositories.ScheduleRepository) SchemaSwitch {
	return &schemaSwitch{graphs: graphs, schedules: schedules, now: time.Now}
}

func (s *schemaSwitch) Disable(schemaID, reason string) (*SchemaState, error) {
	if utf8.RuneCountInString(reason) > maxDisableReason {
		return nil, ErrInvalidDisableReason
	}
	if _, err := s.state(schemaID); err != nil {
		return nil, err
	}
	if err := s.graphs.Disable(schemaID, workflow.Disabled{At: s.now().UTC().Truncate(time.Microsecond), Reason: reason}); err != nil {
		return nil, err
	}
	return s.state(schemaID)
}

func (s *schemaSwitch) Enable(schemaID string) (*SchemaState, error) {
	state, err := s.state(schemaID)
	if err != nil || state.Disabled == nil {
		return state, err
	}
	// The cursor moves first, so no replica takes the time it was off for runs that were missed.
	if err := s.skipMissed(schemaID); err != nil {
		return nil, err
	}
	if err := s.graphs.Enable(schemaID); err != nil {
		return nil, err
	}
	state.Disabled = nil
	return state, nil
}

// skipMissed moves the schedule of a workflow to now. A paused one stays as it is: resuming it decides
// what happens with the time in between.
func (s *schemaSwitch) skipMissed(schemaID string) error {
	stored, err := findSchedule(s.schedules, schemaID)
	if err != nil || stored == nil || stored.Paused() {
		return err
	}
	graph, err := s.graphs.FindByID(schemaID)
	if err != nil {
		return err
	}
	def, err := scheduleDefinition(schemaID, graph)
	if def == nil || err != nil {
		return nil // it has no schedule that could start anything
	}
	_, err = s.schedules.Advance(schemaID, stored.Cursor, def.Skip(stored.Cursor, s.now()), nil, nil)
	return err
}

func (s *schemaSwitch) Delete(schemaID string, force bool) error {
	state, err := s.state(schemaID)
	if err != nil {
		return err
	}
	if len(state.UsedBy) > 0 && !force {
		return &SchemaInUseError{SchemaID: schemaID, UsedBy: state.UsedBy}
	}
	return s.graphs.Delete(schemaID, s.now().UTC().Truncate(time.Microsecond))
}

// state reads the list and not the definition, so that a workflow whose definition is lost can be
// turned off and deleted too.
func (s *schemaSwitch) state(schemaID string) (*SchemaState, error) {
	items, err := s.graphs.List()
	if err != nil {
		return nil, err
	}
	var state *SchemaState
	usedBy := []string{}
	for _, item := range items {
		if item.SchemaID == schemaID {
			state = &SchemaState{SchemaID: schemaID, Disabled: item.Disabled}
			continue
		}
		graph, err := s.graphs.FindByID(item.SchemaID)
		if errors.Is(err, repositories.ErrGraphNotFound) || errors.Is(err, objectstore.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read workflow %s: %w", item.SchemaID, err)
		}
		schema := graph.Schema()
		if schema.Starts(schemaID) {
			usedBy = append(usedBy, item.SchemaID)
		}
	}
	if state == nil {
		return nil, repositories.ErrGraphNotFound
	}
	state.UsedBy = usedBy
	return state, nil
}

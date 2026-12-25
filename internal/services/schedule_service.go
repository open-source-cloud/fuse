package services

import (
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
)

const (
	// maxBackfillSlots is how many times one backfill may cover.
	maxBackfillSlots = 10_000
	// maxBackfillConcurrency is how many runs of a backfill may be open at once.
	maxBackfillConcurrency = 50
	// maxPauseReason is the length of the column that keeps it.
	maxPauseReason = 500
	// nextRunsShown is how many of the next runs a schedule lists.
	nextRunsShown = 5
)

var (
	// ErrNoCronTrigger is returned for a schema that does not run on a schedule.
	ErrNoCronTrigger = errors.New("the schema has no cron trigger")
	// ErrInvalidScheduleRequest is returned when the caller asked for something that cannot be done.
	ErrInvalidScheduleRequest = errors.New("invalid schedule request")
)

type (
	// ScheduleService pauses and resumes the cron triggers of schemas and runs past periods (ADR-0081).
	ScheduleService interface {
		// List returns the schedule of every schema with a cron trigger.
		List() ([]ScheduleInfo, error)
		// Get returns the schedule of one schema.
		Get(schemaID string) (*ScheduleInfo, error)
		// Pause puts a schedule on hold. Pausing it again changes nothing.
		Pause(schemaID, reason string) (*ScheduleInfo, error)
		// Resume ends the hold. runMissed also runs the times that passed meanwhile.
		Resume(schemaID string, runMissed bool) (*ScheduleInfo, error)
		// Runs returns a page of the runs of a schedule, latest first, and how many there are.
		Runs(schemaID string, page, size int) ([]*schedule.Run, int, error)
		// Backfills returns the past periods a schedule was asked to run, latest first.
		Backfills(schemaID string) ([]*schedule.Backfill, error)
		// Backfill runs a past period. It returns how many runs that takes.
		Backfill(schemaID string, req BackfillRequest) (*schedule.Backfill, int, error)
		// CancelBackfill starts no more runs of a backfill. The ones that started go on.
		CancelBackfill(schemaID, backfillID string) (*schedule.Backfill, error)
	}

	// ScheduleInfo is a schedule, where it stands and when it runs next.
	ScheduleInfo struct {
		Definition *schedule.Definition // nil when Err is set
		SchemaID   string
		State      *schedule.State
		NextRuns   []time.Time
		// Err says why the schedule never runs.
		Err error
	}

	// BackfillRequest is a past period to run. From and To are dates in the timezone of the
	// schedule or times in RFC3339 format, and both are part of the period.
	BackfillRequest struct {
		From        string
		To          string // empty means From
		Rerun       bool
		Concurrency int // 0 means 1
	}

	// DefaultScheduleService is the default ScheduleService implementation.
	DefaultScheduleService struct {
		graphs GraphService
		repo   repositories.ScheduleRepository
		now    func() time.Time
	}
)

// NewScheduleService returns a new ScheduleService.
func NewScheduleService(graphs GraphService, repo repositories.ScheduleRepository) ScheduleService {
	return &DefaultScheduleService{graphs: graphs, repo: repo, now: time.Now}
}

// List returns the schedule of every schema with a cron trigger.
func (s *DefaultScheduleService) List() ([]ScheduleInfo, error) {
	items, err := s.graphs.ListSchemas()
	if err != nil {
		return nil, err
	}
	states, err := s.repo.List()
	if err != nil {
		return nil, err
	}
	stored := make(map[string]*schedule.State, len(states))
	for _, state := range states {
		stored[state.SchemaID] = state
	}
	infos := make([]ScheduleInfo, 0, len(states))
	for _, item := range items {
		def, err := s.definition(item.SchemaID)
		if errors.Is(err, ErrNoCronTrigger) || errors.Is(err, repositories.ErrGraphNotFound) {
			continue
		}
		infos = append(infos, s.info(item.SchemaID, def, stored[item.SchemaID], err))
	}
	return infos, nil
}

// Get returns the schedule of one schema.
func (s *DefaultScheduleService) Get(schemaID string) (*ScheduleInfo, error) {
	def, defErr := s.definition(schemaID)
	if defErr != nil && !errors.Is(defErr, ErrInvalidScheduleRequest) && !errors.Is(defErr, ErrSchemaDisabled) {
		return nil, defErr
	}
	state, err := findSchedule(s.repo, schemaID)
	if err != nil {
		return nil, err
	}
	info := s.info(schemaID, def, state, defErr)
	return &info, nil
}

// Pause puts a schedule on hold.
func (s *DefaultScheduleService) Pause(schemaID, reason string) (*ScheduleInfo, error) {
	if len([]rune(reason)) > maxPauseReason {
		return nil, fmt.Errorf("%w: reason has more than %d characters", ErrInvalidScheduleRequest, maxPauseReason)
	}
	if _, _, err := s.load(schemaID); err != nil {
		return nil, err
	}
	if _, err := s.repo.Pause(schemaID, reason, s.stamp()); err != nil {
		return nil, err
	}
	return s.Get(schemaID)
}

// Resume ends the hold.
func (s *DefaultScheduleService) Resume(schemaID string, runMissed bool) (*ScheduleInfo, error) {
	def, state, err := s.load(schemaID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	var missed *schedule.Backfill
	if from := def.Next(state.Cursor); runMissed && state.Paused() && !from.IsZero() && !from.After(now) {
		missed = schedule.NewBackfill(def, schedule.OriginResume, from, now, now)
		if _, err := s.countSlots(def, missed); err != nil {
			return nil, err
		}
	}
	if _, err := s.repo.Resume(schemaID, def.Skip(state.Cursor, now), missed); err != nil {
		return nil, err
	}
	return s.Get(schemaID)
}

// Runs returns a page of the runs of a schedule.
func (s *DefaultScheduleService) Runs(schemaID string, page, size int) ([]*schedule.Run, int, error) {
	if err := s.checkScheduled(schemaID); err != nil {
		return nil, 0, err
	}
	return s.repo.ListRuns(schemaID, page, size)
}

// Backfills returns the past periods a schedule was asked to run.
func (s *DefaultScheduleService) Backfills(schemaID string) ([]*schedule.Backfill, error) {
	if err := s.checkScheduled(schemaID); err != nil {
		return nil, err
	}
	return s.repo.ListBackfills(schemaID)
}

// Backfill runs a past period.
func (s *DefaultScheduleService) Backfill(schemaID string, req BackfillRequest) (*schedule.Backfill, int, error) {
	if req.Concurrency < 0 || req.Concurrency > maxBackfillConcurrency {
		return nil, 0, fmt.Errorf("%w: concurrency must be between 1 and %d", ErrInvalidScheduleRequest, maxBackfillConcurrency)
	}
	if _, err := s.definition(schemaID); errors.Is(err, ErrSchemaDisabled) {
		return nil, 0, err
	}
	def, state, err := s.load(schemaID)
	if err != nil {
		return nil, 0, err
	}
	from, to, err := period(req, def.Location())
	if err != nil {
		return nil, 0, err
	}
	limit := s.now()
	if next := def.Next(state.Cursor); !state.Paused() && !next.After(limit) {
		limit = state.Cursor // the slots after it are about to be started by the schedule
	}
	if to.After(limit) {
		to = limit
	}
	if from.After(to) {
		return nil, 0, fmt.Errorf("%w: the period has not passed yet", ErrInvalidScheduleRequest)
	}
	b := schedule.NewBackfill(def, schedule.OriginRequest, from, to, s.now())
	b.Rerun = req.Rerun
	b.Concurrency = max(req.Concurrency, 1)
	slots, err := s.countSlots(def, b)
	if err != nil {
		return nil, 0, err
	}
	if slots == 0 {
		return nil, 0, fmt.Errorf("%w: there is nothing to run from %s to %s; set rerun to run again what already ran",
			ErrInvalidScheduleRequest, from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	if err := s.repo.CreateBackfill(b); err != nil {
		return nil, 0, err
	}
	return b, slots, nil
}

// CancelBackfill starts no more runs of a backfill.
func (s *DefaultScheduleService) CancelBackfill(schemaID, backfillID string) (*schedule.Backfill, error) {
	if _, err := s.repo.GetBackfill(schemaID, backfillID); err != nil {
		return nil, err
	}
	if _, err := s.repo.EndBackfill(backfillID, schedule.BackfillCancelled, s.stamp()); err != nil {
		return nil, err
	}
	return s.repo.GetBackfill(schemaID, backfillID)
}

// countSlots returns how many runs a backfill will start.
func (s *DefaultScheduleService) countSlots(def *schedule.Definition, b *schedule.Backfill) (int, error) {
	if !def.Config.UsesScheduleTime() {
		return 0, fmt.Errorf("%w: a run could not tell which time it stands for; "+
			"put {{schedule.date}} or {{schedule.time}} in triggerConfig.cron.input", ErrInvalidScheduleRequest)
	}
	total := 0
	for slot := def.Next(b.Cursor); !slot.IsZero() && !slot.After(b.To); slot = def.Next(slot) {
		if total++; total > maxBackfillSlots {
			return 0, fmt.Errorf("%w: the period has more than %d runs, ask for a shorter one", ErrInvalidScheduleRequest, maxBackfillSlots)
		}
	}
	if b.Rerun || total == 0 {
		return total, nil
	}
	slots, err := s.repo.SlotsDone(b.SchemaID, b.Cursor, b.To)
	if err != nil {
		return 0, err
	}
	done := make(map[time.Time]bool, len(slots))
	for _, slot := range slots {
		done[slot] = true
	}
	return total - len(done), nil
}

// definition returns the schedule of a schema. For one that is turned off it returns ErrSchemaDisabled
// too.
func (s *DefaultScheduleService) definition(schemaID string) (*schedule.Definition, error) {
	graph, err := s.graphs.FindByID(schemaID)
	if err != nil {
		return nil, err
	}
	def, err := scheduleDefinition(schemaID, graph)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidScheduleRequest, err)
	}
	if def == nil {
		return nil, ErrNoCronTrigger
	}
	if graph.Disabled() != nil {
		return def, ErrSchemaDisabled
	}
	return def, nil
}

// checkScheduled returns an error when the schema has no cron trigger.
func (s *DefaultScheduleService) checkScheduled(schemaID string) error {
	_, err := s.definition(schemaID)
	if err != nil && !errors.Is(err, ErrInvalidScheduleRequest) && !errors.Is(err, ErrSchemaDisabled) {
		return err
	}
	return nil
}

// load returns a schedule and its state, which it stores first when the schema was just saved.
func (s *DefaultScheduleService) load(schemaID string) (*schedule.Definition, *schedule.State, error) {
	def, err := s.definition(schemaID)
	if err != nil && !errors.Is(err, ErrSchemaDisabled) {
		return nil, nil, err
	}
	state, err := findSchedule(s.repo, schemaID)
	if err != nil {
		return nil, nil, err
	}
	state, err = SyncSchedule(s.repo, def, state, s.now())
	return def, state, err
}

func (s *DefaultScheduleService) info(schemaID string, def *schedule.Definition, state *schedule.State, err error) ScheduleInfo {
	info := ScheduleInfo{SchemaID: schemaID, Definition: def, State: state, Err: err, NextRuns: []time.Time{}}
	if err != nil || (state != nil && state.Paused()) {
		return info
	}
	next := s.now()
	if state != nil && def.IsInterval() {
		next = def.Skip(state.Cursor, next)
	}
	for range nextRunsShown {
		if next = def.Next(next); next.IsZero() {
			break
		}
		info.NextRuns = append(info.NextRuns, next.In(def.Location()))
	}
	return info
}

func (s *DefaultScheduleService) stamp() time.Time { return s.now().UTC().Truncate(time.Microsecond) }

// period reads the bounds of a backfill. A date covers the whole day.
func period(req BackfillRequest, loc *time.Location) (from, to time.Time, err error) {
	if req.From == "" {
		return from, to, fmt.Errorf("%w: from is required", ErrInvalidScheduleRequest)
	}
	if req.To == "" {
		req.To = req.From
	}
	if from, _, err = parseBound(req.From, loc); err != nil {
		return from, to, fmt.Errorf("%w: from %w", ErrInvalidScheduleRequest, err)
	}
	if _, to, err = parseBound(req.To, loc); err != nil {
		return from, to, fmt.Errorf("%w: to %w", ErrInvalidScheduleRequest, err)
	}
	if from.After(to) {
		return from, to, fmt.Errorf("%w: from is after to", ErrInvalidScheduleRequest)
	}
	return from, to, nil
}

// parseBound returns the first and the last second of a date, or the same time twice.
func parseBound(value string, loc *time.Location) (first, last time.Time, err error) {
	if day, dayErr := time.ParseInLocation(time.DateOnly, value, loc); dayErr == nil {
		return day, day.AddDate(0, 0, 1).Add(-time.Second), nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return first, last, errors.New("must be a date (2026-12-31) or a time in RFC3339 format")
	}
	return at, at, nil
}

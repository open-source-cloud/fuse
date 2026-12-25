package services

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// ReplayVersionActive runs a replay on the version of the schema that is active now.
	ReplayVersionActive = "active"
	// ReplayVersionOriginal runs a replay on the version the execution started with.
	ReplayVersionOriginal = "original"
	// MaxReplayBatch is the most executions one batch can have.
	MaxReplayBatch = 10000

	maxWorkflowIDLength = 36
	// maxNodeIDLength is the longest step ID that a batch can save.
	maxNodeIDLength = 128
)

type (
	// Replay is a new execution that runs a past one again, before it is saved.
	Replay struct {
		SourceWorkflowID string
		SchemaID         string
		// SchemaVersion is 0 for a schema that has no saved versions.
		SchemaVersion int
		Environment   string
		Plan          *workflow.ReplayPlan

		graph *workflow.Graph
	}

	// ReplayBatchRequest selects executions of one schema: by ID, or by filter when there is no ID.
	ReplayBatchRequest struct {
		WorkflowIDs []string
		Filter      repositories.ReplaySourceFilter
		Options     workflow.ReplayOptions
		// Version is ReplayVersionActive (also when empty), ReplayVersionOriginal or a number.
		Version string
	}

	// ReplayService runs past executions again (ADR-0080).
	ReplayService interface {
		// Prepare works out the replay of an ended execution without saving anything.
		Prepare(sourceID string, version string, opts workflow.ReplayOptions) (*Replay, error)
		// Save stores a prepared replay under workflowID. It runs once the supervisor is told to
		// trigger that workflow.
		Save(replay *Replay, workflowID pkgwf.ID) error
		// PrepareBatch checks the request and returns the batch with the executions it selects,
		// without saving anything.
		PrepareBatch(req ReplayBatchRequest) (*repositories.ReplayBatch, []string, error)
		// StartItem prepares and saves the replay of a claimed item of a batch and records it. It
		// returns nil when the execution had to be skipped.
		StartItem(batch repositories.ReplayBatch, item repositories.ReplayItem) (*Replay, error)
	}

	// DefaultReplayService is the default implementation of ReplayService.
	DefaultReplayService struct {
		graphs    GraphService
		workflows repositories.WorkflowRepository
		journals  repositories.JournalRepository
		replays   repositories.ReplayRepository
		contracts *contract.Checker
	}
)

// NewReplayService returns a new ReplayService.
func NewReplayService(
	graphs GraphService,
	workflows repositories.WorkflowRepository,
	journals repositories.JournalRepository,
	replays repositories.ReplayRepository,
	contracts *contract.Checker,
) ReplayService {
	return &DefaultReplayService{graphs: graphs, workflows: workflows, journals: journals, replays: replays, contracts: contracts}
}

func replayInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", workflow.ErrReplayInvalid, fmt.Sprintf(format, args...))
}

// Prepare works out the replay of an ended execution without saving anything.
func (s *DefaultReplayService) Prepare(sourceID, version string, opts workflow.ReplayOptions) (*Replay, error) {
	source, err := s.workflows.Get(sourceID)
	if err != nil {
		return nil, replayDataError(err)
	}
	if !source.State().IsTerminal() {
		return nil, replayInvalid("the execution is %s, only an ended one can run again", source.State())
	}
	replay := &Replay{SourceWorkflowID: sourceID, SchemaID: source.Schema().ID, Environment: source.Environment()}

	if version == ReplayVersionOriginal {
		original, err := s.replays.SchemaVersion(sourceID)
		if err != nil {
			return nil, err
		}
		if original == 0 {
			return nil, replayInvalid("the version the execution ran on was not recorded, choose one by number")
		}
		version = strconv.Itoa(original)
	}
	if replay.graph, replay.SchemaVersion, err = s.graph(replay.SchemaID, version); err != nil {
		return nil, err
	}

	journal, err := s.journals.LoadAll(sourceID)
	if err != nil {
		return nil, replayDataError(err)
	}
	if replay.Plan, err = workflow.PlanReplay(replay.graph, journal, opts); err != nil {
		return nil, err
	}
	if err := s.checkInput(replay); err != nil {
		return nil, err
	}
	return replay, nil
}

// checkInput refuses a replay whose trigger input does not fit the version of the workflow it runs
// on, so the caller hears it instead of getting an execution that fails at once (ADR-0082).
func (s *DefaultReplayService) checkInput(replay *Replay) error {
	schema := replay.graph.Schema()
	input, _ := workflow.AcceptedInput(replay.Plan.Entries)
	err := s.contracts.Input(&schema, input)
	if err == nil || errors.Is(err, contract.ErrUnavailable) {
		return err
	}
	return replayInvalid("the input does not fit the workflow: %s", err)
}

// replayDataError tells an execution whose data is gone from a store that does not answer.
func replayDataError(err error) error {
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return replayInvalid("some of the data of the execution was deleted")
	}
	return err
}

// graph returns the schema at a version given by number, or at the active one.
func (s *DefaultReplayService) graph(schemaID, version string) (*workflow.Graph, int, error) {
	if version == "" || version == ReplayVersionActive {
		return s.activeGraph(schemaID)
	}
	number, err := strconv.Atoi(version)
	if err != nil || number < 1 {
		return nil, 0, replayInvalid("version must be %q, %q or a number", ReplayVersionActive, ReplayVersionOriginal)
	}
	graph, err := s.graphs.FindByIDAndVersion(schemaID, number)
	if errors.Is(err, repositories.ErrSchemaVersionNotFound) {
		return nil, 0, replayInvalid("schema %s has no version %d", schemaID, number)
	}
	return graph, number, err
}

func (s *DefaultReplayService) activeGraph(schemaID string) (*workflow.Graph, int, error) {
	history, err := s.graphs.GetVersionHistory(schemaID)
	if err != nil {
		return nil, 0, err
	}
	graph, err := s.graphs.FindByIDAndVersion(schemaID, history.ActiveVersion)
	if errors.Is(err, repositories.ErrSchemaVersionNotFound) {
		// The schema was last saved before versions existed.
		graph, err = s.graphs.FindByID(schemaID)
		return graph, 0, err
	}
	return graph, history.ActiveVersion, err
}

// Save stores a prepared replay under workflowID.
func (s *DefaultReplayService) Save(replay *Replay, workflowID pkgwf.ID) error {
	wf := workflow.New(workflowID, replay.graph, replay.Environment)
	if input, ok := workflow.AcceptedInput(replay.Plan.Entries); ok {
		wf.SetRunMetadata(input)
	}
	return s.replays.Create(wf, replay.SourceWorkflowID, replay.SchemaVersion, replay.Plan.Entries)
}

// PrepareBatch checks the request and selects the executions.
func (s *DefaultReplayService) PrepareBatch(req ReplayBatchRequest) (*repositories.ReplayBatch, []string, error) {
	version := req.Version
	if version == ReplayVersionOriginal {
		version = ReplayVersionActive
	}
	graph, number, err := s.graph(req.Filter.SchemaID, version)
	if err != nil {
		return nil, nil, err
	}
	if req.Version == ReplayVersionOriginal {
		// Each execution is checked on its own version when its turn comes.
		number = 0
	} else if err := workflow.CheckReplayOptions(graph, req.Options); err != nil {
		return nil, nil, err
	}

	// On the original version nothing has checked the steps yet, and the batch has to hold their IDs.
	for _, id := range append([]string{req.Options.FromNode}, req.Options.KeepResults...) {
		if utf8.RuneCountInString(id) > maxNodeIDLength {
			return nil, nil, replayInvalid("%q is not a step ID", id)
		}
	}
	req.Options.KeepResults = slices.Compact(slices.Sorted(slices.Values(req.Options.KeepResults)))

	for _, id := range req.WorkflowIDs {
		if id == "" || len(id) > maxWorkflowIDLength {
			return nil, nil, replayInvalid("%q is not a workflow ID", id)
		}
	}
	sourceIDs := slices.Compact(slices.Sorted(slices.Values(req.WorkflowIDs)))
	if len(sourceIDs) == 0 {
		if sourceIDs, err = s.replays.FindSources(req.Filter, MaxReplayBatch+1); err != nil {
			return nil, nil, err
		}
	}
	if len(sourceIDs) > MaxReplayBatch {
		return nil, nil, replayInvalid("more than %d executions selected, choose a shorter period", MaxReplayBatch)
	}
	return &repositories.ReplayBatch{
		ID:            uuid.NewString(),
		SchemaID:      req.Filter.SchemaID,
		SchemaVersion: number,
		Options:       req.Options,
		State:         repositories.ReplayBatchRunning,
		CreatedAt:     time.Now().UTC(),
	}, sourceIDs, nil
}

// StartItem saves the replay of a claimed item, or skips the execution with the reason. After any
// other error the item stays claimed, and is tried again when its claim times out.
func (s *DefaultReplayService) StartItem(batch repositories.ReplayBatch, item repositories.ReplayItem) (*Replay, error) {
	replay, err := s.saveItem(batch, item)
	switch {
	case errors.Is(err, repositories.ErrWorkflowExists):
		// Another node saved the replay and stopped before it could say so. The workflow is
		// recovered like any other whose node stopped.
		return nil, s.replays.EndItem(batch.ID, item.Position, repositories.ReplayItemStarted, "")
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		return nil, s.replays.EndItem(batch.ID, item.Position, repositories.ReplayItemSkipped, ReplaySourceGone)
	case errors.Is(err, workflow.ErrReplayInvalid), errors.Is(err, repositories.ErrGraphNotFound):
		return nil, s.replays.EndItem(batch.ID, item.Position, repositories.ReplayItemSkipped, err.Error())
	case err != nil:
		return nil, err
	}
	return replay, s.replays.EndItem(batch.ID, item.Position, repositories.ReplayItemStarted, "")
}

func (s *DefaultReplayService) saveItem(batch repositories.ReplayBatch, item repositories.ReplayItem) (*Replay, error) {
	if s.workflows.Exists(item.WorkflowID) {
		return nil, repositories.ErrWorkflowExists
	}
	version := ReplayVersionOriginal
	if batch.SchemaVersion > 0 {
		version = strconv.Itoa(batch.SchemaVersion)
	}
	replay, err := s.Prepare(item.SourceWorkflowID, version, batch.Options)
	if err != nil {
		return nil, err
	}
	if replay.SchemaID != batch.SchemaID {
		return nil, replayInvalid("the execution belongs to schema %s", replay.SchemaID)
	}
	return replay, s.Save(replay, pkgwf.ID(item.WorkflowID))
}

// ReplaySourceGone explains why an execution cannot be found.
const ReplaySourceGone = "the execution does not exist, or was deleted after its retention period"

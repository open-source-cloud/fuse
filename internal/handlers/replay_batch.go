package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// ReplayBatchesHandler handles POST /v1/replays
	ReplayBatchesHandler struct {
		Handler
		replays          services.ReplayService
		replayRepo       repositories.ReplayRepository
		idempotencyStore idempotency.Store
		idempotencyTTL   time.Duration
	}
	// ReplayBatchesHandlerFactory is a factory for creating ReplayBatchesHandler actors
	ReplayBatchesHandlerFactory HandlerFactory[*ReplayBatchesHandler]

	// ReplayBatchHandler handles GET /v1/replays/{batchID}
	ReplayBatchHandler struct {
		Handler
		replayRepo repositories.ReplayRepository
	}
	// ReplayBatchHandlerFactory is a factory for creating ReplayBatchHandler actors
	ReplayBatchHandlerFactory HandlerFactory[*ReplayBatchHandler]

	// CancelReplayBatchHandler handles POST /v1/replays/{batchID}/cancel
	CancelReplayBatchHandler struct {
		Handler
		replayRepo repositories.ReplayRepository
	}
	// CancelReplayBatchHandlerFactory is a factory for creating CancelReplayBatchHandler actors
	CancelReplayBatchHandlerFactory HandlerFactory[*CancelReplayBatchHandler]
)

const (
	// ReplayBatchesHandlerName is the name of the ReplayBatchesHandler actor
	ReplayBatchesHandlerName = "replay_batches_handler"
	// ReplayBatchesHandlerPoolName is the name of the ReplayBatchesHandler pool
	ReplayBatchesHandlerPoolName = "replay_batches_handler_pool"
	// ReplayBatchHandlerName is the name of the ReplayBatchHandler actor
	ReplayBatchHandlerName = "replay_batch_handler"
	// ReplayBatchHandlerPoolName is the name of the ReplayBatchHandler pool
	ReplayBatchHandlerPoolName = "replay_batch_handler_pool"
	// CancelReplayBatchHandlerName is the name of the CancelReplayBatchHandler actor
	CancelReplayBatchHandlerName = "cancel_replay_batch_handler"
	// CancelReplayBatchHandlerPoolName is the name of the CancelReplayBatchHandler pool
	CancelReplayBatchHandlerPoolName = "cancel_replay_batch_handler_pool"

	// replayPageSize is how many executions of a batch one response lists.
	replayPageSize = 100
)

// NewReplayBatchesHandlerFactory creates a new ReplayBatchesHandlerFactory
func NewReplayBatchesHandlerFactory(
	replays services.ReplayService, repo repositories.ReplayRepository, store idempotency.Store, cfg *config.Config,
) *ReplayBatchesHandlerFactory {
	return &ReplayBatchesHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ReplayBatchesHandler{
				replays: replays, replayRepo: repo, idempotencyStore: store, idempotencyTTL: cfg.Idempotency.TTL,
			}
		},
	}
}

// NewReplayBatchHandlerFactory creates a new ReplayBatchHandlerFactory
func NewReplayBatchHandlerFactory(repo repositories.ReplayRepository) *ReplayBatchHandlerFactory {
	return &ReplayBatchHandlerFactory{
		Factory: func() gen.ProcessBehavior { return &ReplayBatchHandler{replayRepo: repo} },
	}
}

// NewCancelReplayBatchHandlerFactory creates a new CancelReplayBatchHandlerFactory
func NewCancelReplayBatchHandlerFactory(repo repositories.ReplayRepository) *CancelReplayBatchHandlerFactory {
	return &CancelReplayBatchHandlerFactory{
		Factory: func() gen.ProcessBehavior { return &CancelReplayBatchHandler{replayRepo: repo} },
	}
}

// HandlePost handles POST /v1/replays
// @Summary Replay many executions
// @Description Runs ended executions of a schema again, a few at a time. Sub-workflows and earlier replays are not selected by status or time.
// @Tags replays
// @Accept json
// @Produce json
// @Param request body dtos.CreateReplayBatchRequest true "Which executions, where to start and with what"
// @Success 200 {object} dtos.CreateReplayBatchResponse "Dry run, or the key was used before"
// @Success 202 {object} dtos.CreateReplayBatchResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/replays [post]
func (h *ReplayBatchesHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.CreateReplayBatchRequest
	if err := bindReplayJSON(r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	if err := checkReplaySelection(req); err != nil {
		return h.sendReplayError(w, err)
	}

	batch, sourceIDs, err := h.replays.PrepareBatch(services.ReplayBatchRequest{
		WorkflowIDs: req.WorkflowIDs,
		Filter:      repositories.ReplaySourceFilter{SchemaID: req.SchemaID, Status: req.Status, From: req.From, To: req.To},
		Options:     replayOptions(req.ReplayOptions),
		Version:     req.Version,
	})
	if err != nil {
		return h.sendReplayError(w, err)
	}
	res := dtos.CreateReplayBatchResponse{Selected: len(sourceIDs), Version: batch.SchemaVersion, DryRun: req.DryRun}
	if req.DryRun {
		res.WorkflowIDs = sourceIDs[:min(len(sourceIDs), replayPageSize)]
		return h.SendJSON(w, http.StatusOK, res)
	}
	if len(sourceIDs) == 0 {
		return h.sendReplayError(w, fmt.Errorf("%w: no execution matches", internalworkflow.ErrReplayInvalid))
	}

	key := newReplayKey(h.idempotencyStore, h.idempotencyTTL, "replays:", req.IdempotencyKey)
	if existing, used := key.claim(batch.ID); used {
		return h.SendJSON(w, http.StatusOK, dtos.CreateReplayBatchResponse{
			BatchID: existing, Selected: len(sourceIDs), Deduplicated: true,
		})
	}
	if err := h.replayRepo.CreateBatch(*batch, sourceIDs); err != nil {
		key.release(h.Log())
		return h.SendInternalError(w, err)
	}
	if err := h.Send(gen.Atom(actornames.ReplayRunnerName), messaging.Message{Type: messaging.RunReplays}); err != nil {
		h.Log().Warning("replay batch %s waits for the next look for new batches: %s", batch.ID, err)
	}
	res.BatchID = batch.ID
	return h.SendJSON(w, http.StatusAccepted, res)
}

func checkReplaySelection(req dtos.CreateReplayBatchRequest) error {
	filtered := req.Status != "" || !req.From.IsZero() || !req.To.IsZero()
	switch {
	case req.SchemaID == "":
		return fmt.Errorf("%w: schemaId is required", internalworkflow.ErrReplayInvalid)
	case len(req.WorkflowIDs) > 0 && filtered:
		return fmt.Errorf("%w: use workflowIds, or status, from and to", internalworkflow.ErrReplayInvalid)
	case req.Status != "" && !internalworkflow.State(req.Status).IsTerminal():
		return fmt.Errorf("%w: status must be finished, error or cancelled", internalworkflow.ErrReplayInvalid)
	}
	return nil
}

// HandleGet handles GET /v1/replays/{batchID}
// @Summary Get a batch of replays
// @Description Returns the progress of a batch and up to 100 of its executions
// @Tags replays
// @Produce json
// @Param batchID path string true "Batch ID"
// @Param after query int false "List executions after this position"
// @Success 200 {object} dtos.ReplayBatchResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/replays/{batchID} [get]
func (h *ReplayBatchHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	batchID, err := h.GetPathParam(r, "batchID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	after := 0
	if value := r.URL.Query().Get("after"); value != "" {
		if after, err = strconv.Atoi(value); err != nil {
			return h.SendBadRequest(w, errors.New("after must be a number"), []string{"after"})
		}
	}

	batch, counts, err := h.replayRepo.FindBatch(batchID)
	if err != nil {
		return h.sendBatchError(w, err)
	}
	items, err := h.replayRepo.FindBatchItems(batchID, after, replayPageSize)
	if err != nil {
		return h.SendInternalError(w, err)
	}

	res := dtos.ReplayBatchResponse{
		BatchID:  batch.ID,
		SchemaID: batch.SchemaID,
		State:    string(batch.State),
		Options: dtos.ReplayOptions{
			FromNode: batch.Options.FromNode, FromFailed: batch.Options.FromFailed,
			Input: batch.Options.Input, KeepResults: batch.Options.KeepResults, Version: services.ReplayVersionOriginal,
		},
		Items:     make([]dtos.ReplayBatchItem, 0, len(items)),
		CreatedAt: batch.CreatedAt,
		EndedAt:   batch.EndedAt,
	}
	if batch.SchemaVersion > 0 {
		res.Options.Version = strconv.Itoa(batch.SchemaVersion)
	}
	for _, count := range counts {
		*replayCounter(&res.Counts, replayItemStatus(count.State, count.WorkflowState)) += count.Items
	}
	for _, item := range items {
		dto := dtos.ReplayBatchItem{
			Position:         item.Position,
			SourceWorkflowID: item.SourceWorkflowID,
			Status:           replayItemStatus(item.State, item.WorkflowState),
			Reason:           item.Reason,
		}
		if item.State == repositories.ReplayItemStarted {
			dto.WorkflowID = item.WorkflowID
		}
		res.Items = append(res.Items, dto)
	}
	if len(items) == replayPageSize {
		res.NextAfter = items[len(items)-1].Position
	}
	return h.SendJSON(w, http.StatusOK, res)
}

const (
	replayPending    = "pending"
	replayRunning    = "running"
	replayFinished   = "finished"
	replayFailed     = "failed"
	replayCancelled  = "cancelled"
	replaySkipped    = "skipped"
	replayNotStarted = "notStarted"
	replayDeleted    = "deleted"
)

// replayItemStatus joins the state of an item with the state of its replay.
func replayItemStatus(state repositories.ReplayItemState, workflowState string) string {
	switch state {
	case repositories.ReplayItemPending, repositories.ReplayItemClaimed:
		return replayPending
	case repositories.ReplayItemSkipped:
		return replaySkipped
	case repositories.ReplayItemCancelled:
		return replayNotStarted
	}
	switch internalworkflow.State(workflowState) {
	case "":
		return replayDeleted
	case internalworkflow.StateFinished:
		return replayFinished
	case internalworkflow.StateError:
		return replayFailed
	case internalworkflow.StateCancelled:
		return replayCancelled
	default:
		return replayRunning
	}
}

func replayCounter(counts *dtos.ReplayBatchCounts, status string) *int {
	return map[string]*int{
		replayPending:    &counts.Pending,
		replayRunning:    &counts.Running,
		replayFinished:   &counts.Finished,
		replayFailed:     &counts.Failed,
		replayCancelled:  &counts.Cancelled,
		replaySkipped:    &counts.Skipped,
		replayNotStarted: &counts.NotStarted,
		replayDeleted:    &counts.Deleted,
	}[status]
}

func (h *Handler) sendBatchError(w http.ResponseWriter, err error) error {
	if errors.Is(err, repositories.ErrReplayBatchNotFound) {
		return h.SendNotFound(w, "replay batch not found", []string{"batchID"})
	}
	return h.SendInternalError(w, err)
}

// HandlePost handles POST /v1/replays/{batchID}/cancel
// @Summary Cancel a batch of replays
// @Description Stops the batch from starting more replays. The ones that already run go on.
// @Tags replays
// @Produce json
// @Param batchID path string true "Batch ID"
// @Success 200 {object} dtos.CancelReplayBatchResponse "State of the batch, which may have ended before"
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/replays/{batchID}/cancel [post]
func (h *CancelReplayBatchHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	batchID, err := h.GetPathParam(r, "batchID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	if _, err := h.replayRepo.CancelBatch(batchID); err != nil {
		return h.SendInternalError(w, err)
	}
	batch, _, err := h.replayRepo.FindBatch(batchID)
	if err != nil {
		return h.sendBatchError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.CancelReplayBatchResponse{BatchID: batchID, State: string(batch.State)})
}

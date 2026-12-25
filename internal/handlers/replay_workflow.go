package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// ReplayWorkflowHandler handles POST /v1/workflows/{workflowID}/replay
	ReplayWorkflowHandler struct {
		Handler
		replays          services.ReplayService
		acceptor         services.WorkflowAcceptor
		idempotencyStore idempotency.Store
		idempotencyTTL   time.Duration
	}
	// ReplayWorkflowHandlerFactory is a factory for creating ReplayWorkflowHandler actors
	ReplayWorkflowHandlerFactory HandlerFactory[*ReplayWorkflowHandler]
)

const (
	// ReplayWorkflowHandlerName is the name of the ReplayWorkflowHandler actor
	ReplayWorkflowHandlerName = "replay_workflow_handler"
	// ReplayWorkflowHandlerPoolName is the name of the ReplayWorkflowHandler pool
	ReplayWorkflowHandlerPoolName = "replay_workflow_handler_pool"
)

// NewReplayWorkflowHandlerFactory creates a new ReplayWorkflowHandlerFactory
func NewReplayWorkflowHandlerFactory(replays services.ReplayService, acceptor services.WorkflowAcceptor, store idempotency.Store, cfg *config.Config) *ReplayWorkflowHandlerFactory {
	return &ReplayWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ReplayWorkflowHandler{replays: replays, acceptor: acceptor, idempotencyStore: store, idempotencyTTL: cfg.Idempotency.TTL}
		},
	}
}

// HandlePost handles POST /v1/workflows/{workflowID}/replay
// @Summary Replay an execution
// @Description Runs an ended execution again as a new one, from any step. The steps before it are not run: their saved results are used.
// @Tags replays
// @Accept json
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param request body dtos.ReplayWorkflowRequest false "Where to start and with what"
// @Success 200 {object} dtos.ReplayWorkflowResponse "Dry run, or the key was used before"
// @Success 202 {object} dtos.ReplayWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/replay [post]
func (h *ReplayWorkflowHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	sourceID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	var req dtos.ReplayWorkflowRequest
	if err := bindReplayJSON(r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}

	replay, err := h.replays.Prepare(sourceID, req.Version, replayOptions(req.ReplayOptions))
	if err != nil {
		return h.sendReplayError(w, err)
	}
	res := dtos.ReplayWorkflowResponse{
		SourceWorkflowID: sourceID,
		SchemaID:         replay.SchemaID,
		Version:          replay.SchemaVersion,
		Environment:      replay.Environment,
		Start:            replay.Plan.Start,
		Reused:           replay.Plan.Reused,
		Run:              replay.Plan.Run,
		DryRun:           req.DryRun,
	}
	if req.DryRun {
		return h.SendJSON(w, http.StatusOK, res)
	}

	workflowID := workflow.NewID()
	key := newReplayKey(h.idempotencyStore, h.idempotencyTTL, "replay:"+sourceID+":", req.IdempotencyKey)
	existing, used := key.claim(workflowID.String())
	if used {
		// Without a saved replay, the node that claimed the key stopped too early or is about to save it.
		workflowID = workflow.ID(existing)
	}
	if !used || !h.acceptor.Accepted(workflowID) {
		err = h.replays.Save(replay, workflowID)
		used = errors.Is(err, repositories.ErrWorkflowExists)
	}
	if used {
		return h.SendJSON(w, http.StatusOK, dtos.ReplayWorkflowResponse{
			WorkflowID: workflowID.String(), SourceWorkflowID: sourceID, Deduplicated: true,
		})
	}
	if err != nil {
		key.release(h.Log())
		return h.SendInternalError(w, err)
	}
	// The replay is saved. If this message is lost, it starts like any other workflow whose node
	// stopped too early.
	if err := h.Send(WorkflowSupervisorName, messaging.NewTriggerWorkflowMessage(replay.SchemaID, workflowID)); err != nil {
		h.Log().Error("failed to start replay %s, it waits for recovery: %s", workflowID, err)
	}
	res.WorkflowID = workflowID.String()
	return h.SendJSON(w, http.StatusAccepted, res)
}

// bindReplayJSON reads a request of the replay API. Unknown fields are refused, because a
// misspelled option would run steps again that the caller meant to leave alone.
func bindReplayJSON(r *http.Request, v any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func replayOptions(o dtos.ReplayOptions) internalworkflow.ReplayOptions {
	return internalworkflow.ReplayOptions{
		FromNode: o.FromNode, FromFailed: o.FromFailed, Input: o.Input, KeepResults: o.KeepResults,
	}
}

// sendReplayError answers with the reason a replay is not possible.
func (h *Handler) sendReplayError(w http.ResponseWriter, err error) error {
	switch {
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		return h.SendNotFound(w, services.ReplaySourceGone, []string{"workflowID"})
	case errors.Is(err, repositories.ErrGraphNotFound):
		return h.SendNotFound(w, "schema not found", []string{"schemaId"})
	case errors.Is(err, internalworkflow.ErrReplayInvalid):
		return h.SendJSON(w, http.StatusBadRequest, dtos.BadRequestError{
			Message: err.Error(), Code: BadRequest, Fields: EmptyFields,
		})
	default:
		return h.SendInternalError(w, err)
	}
}

// replayKey is the idempotency key of a request. Without one, every request is new.
type replayKey struct {
	store idempotency.Store
	ttl   time.Duration
	key   string
}

// newReplayKey keeps the keys of replays apart from the keys of triggers with a prefix.
func newReplayKey(store idempotency.Store, ttl time.Duration, prefix, key string) replayKey {
	if key != "" {
		key = prefix + key
	}
	return replayKey{store: store, ttl: ttl, key: key}
}

// claim takes the key for id, or returns the ID that an earlier request took it for.
func (k replayKey) claim(id string) (string, bool) {
	if k.key == "" {
		return "", false
	}
	return k.store.CheckAndSet(k.key, id, k.ttl)
}

// release frees the key of a request that failed, so a new attempt can use it.
func (k replayKey) release(log gen.Log) {
	if k.key == "" {
		return
	}
	if err := k.store.Delete(k.key); err != nil {
		log.Warning("failed to release idempotency key: %s", err)
	}
}

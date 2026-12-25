package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// WorkerTaskHandlerName is the name of the handler for a step that a worker has.
	WorkerTaskHandlerName = "worker_task_handler"
	// WorkerTaskHandlerPoolName is the name of its pool.
	WorkerTaskHandlerPoolName = "worker_task_handler_pool"

	// LeaseLost is the error code for a step that the worker does not have any more.
	LeaseLost = "LEASE_LOST"

	// MaxWorkerResult bounds the result of a worker, with its files: as much as the engine reads from
	// a worker that it calls.
	MaxWorkerResult = 16 << 20
)

type (
	// WorkerTaskHandler takes heartbeats and results of the steps that workers have (ADR-0097).
	WorkerTaskHandler struct {
		Handler
		tasks *services.WorkerTaskService
	}
	// WorkerTaskHandlerFactory is a factory for creating WorkerTaskHandler actors
	WorkerTaskHandlerFactory HandlerFactory[*WorkerTaskHandler]

	workerAction func(r *http.Request, task *workertask.Task, sender workertask.Sender) (any, error)
)

// NewWorkerTaskHandlerFactory creates the factory.
func NewWorkerTaskHandlerFactory(tasks *services.WorkerTaskService) *WorkerTaskHandlerFactory {
	return &WorkerTaskHandlerFactory{
		Factory: func() gen.ProcessBehavior { return &WorkerTaskHandler{tasks: tasks} },
	}
}

// HandlePost runs the action that the path names.
func (h *WorkerTaskHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(mux.Vars(r)["taskID"], 10, 64)
	if err != nil {
		return h.SendNotFound(w, "task not found", EmptyFields)
	}
	var run workerAction
	switch mux.Vars(r)["action"] {
	case "heartbeat":
		run = h.heartbeat
	case "result":
		run = h.result
	default:
		run = h.release
	}
	sender := h.asyncSender()
	// Saving files can take a while, so it does not hold the actor.
	replyLater(w, r, func(w http.ResponseWriter, r *http.Request) {
		task, err := h.tasks.Find(r.Context(), id)
		if err != nil {
			writeWorkerError(w, err)
			return
		}
		if !worksFor(r, task.PackageID) {
			_ = writeJSON(w, http.StatusForbidden, notThisPackage(task.PackageID))
			return
		}
		reply, err := run(r, task, sender)
		if err != nil {
			writeWorkerError(w, err)
			return
		}
		_ = writeJSON(w, http.StatusOK, reply)
	})
	return nil
}

// heartbeat keeps a step for its worker (POST /v1/worker/tasks/{taskID}/heartbeat)
// @Summary Keep a step
// @Description Says that the worker still does the step, which gives it a new lease from now on. 409 means
// @Description that the worker lost the step, because another one has it or nobody waits for it, and should stop.
// @Tags workers
// @Accept json
// @Produce json
// @Param taskID path string true "Task ID"
// @Param request body dtos.WorkerHeartbeatRequest true "Lease"
// @Success 200 {object} dtos.WorkerHeartbeatResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Security BearerAuth
// @Router /v1/worker/tasks/{taskID}/heartbeat [post]
func (h *WorkerTaskHandler) heartbeat(r *http.Request, task *workertask.Task, _ workertask.Sender) (any, error) {
	var body dtos.WorkerHeartbeatRequest
	if err := decodeWorkerBody(r, &body); err != nil {
		return nil, err
	}
	lease, err := parseWait(body.Lease)
	if err != nil {
		return nil, badWorkerRequest{err: err, field: "lease"}
	}
	until, err := h.tasks.Renew(r.Context(), task, body.LeaseToken, lease)
	return dtos.WorkerHeartbeatResponse{LeaseExpiresAt: until}, err
}

// result takes the result of a step (POST /v1/worker/tasks/{taskID}/result)
// @Summary Send the result of a step
// @Description The workflow goes on with it. Sending the same result again is harmless, so a worker that got
// @Description no reply can repeat it. A result that comes after the lease ended still counts when no other
// @Description worker took the step. 409 means that it does not count.
// @Tags workers
// @Accept json
// @Produce json
// @Param taskID path string true "Task ID"
// @Param request body dtos.WorkerResultRequest true "Result"
// @Success 200 {object} map[string]any
// @Failure 400 {object} dtos.BadRequestError
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 413 {object} dtos.ErrorResponse
// @Security BearerAuth
// @Router /v1/worker/tasks/{taskID}/result [post]
func (h *WorkerTaskHandler) result(r *http.Request, task *workertask.Task, sender workertask.Sender) (any, error) {
	var body dtos.WorkerResultRequest
	if err := decodeWorkerBody(r, &body); err != nil {
		return nil, err
	}
	result := services.TaskResult{Output: workflow.NewFunctionOutput(workflow.FunctionOutputStatus(body.Status), body.Data)}
	for _, f := range body.Files {
		result.Files = append(result.Files, transport.OutputFile{File: f.File, Content: f.ContentBase64})
	}
	return map[string]string{"message": "OK"}, h.tasks.Finish(r.Context(), sender, task, body.LeaseToken, result)
}

// release gives a step back (POST /v1/worker/tasks/{taskID}/release)
// @Summary Give a step back
// @Description For a worker that stops before it did the step: another one gets it at once.
// @Tags workers
// @Accept json
// @Produce json
// @Param taskID path string true "Task ID"
// @Param request body dtos.WorkerReleaseRequest true "Lease"
// @Success 200 {object} map[string]any
// @Failure 400 {object} dtos.BadRequestError
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Security BearerAuth
// @Router /v1/worker/tasks/{taskID}/release [post]
func (h *WorkerTaskHandler) release(r *http.Request, task *workertask.Task, sender workertask.Sender) (any, error) {
	var body dtos.WorkerReleaseRequest
	if err := decodeWorkerBody(r, &body); err != nil {
		return nil, err
	}
	return map[string]string{"message": "OK"}, h.tasks.Release(r.Context(), sender, task, body.LeaseToken)
}

type badWorkerRequest struct {
	err   error
	field string
}

func (e badWorkerRequest) Error() string { return e.err.Error() }

func decodeWorkerBody(r *http.Request, body any) error {
	if err := json.NewDecoder(r.Body).Decode(body); err != nil {
		return badWorkerRequest{err: err, field: "body"}
	}
	return nil
}

func writeWorkerError(w http.ResponseWriter, err error) {
	status, reply := http.StatusBadRequest, dtos.ErrorResponse{Message: err.Error(), Code: BadRequest, Fields: EmptyFields}
	var bad badWorkerRequest
	switch {
	case errors.As(err, &bad):
		reply.Fields = []string{bad.field}
	case errors.Is(err, services.ErrTaskOutput):
		reply.Fields = []string{"status"}
	case errors.Is(err, services.ErrTaskFile):
		reply.Fields = []string{"files"}
	case errors.Is(err, workertask.ErrNotFound):
		status, reply.Code = http.StatusNotFound, EntityNotFound
	case errors.Is(err, workertask.ErrLeaseLost):
		status, reply.Code = http.StatusConflict, LeaseLost
	default:
		writeInternalError(w, "failed to handle a worker task", err)
		return
	}
	_ = writeJSON(w, status, reply)
}

package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/rs/zerolog/log"
)

const (
	// WorkerTakeHandlerName is the name of the handler that gives steps to workers.
	WorkerTakeHandlerName = "worker_take_handler"
	// WorkerTakeHandlerPoolName is the name of its pool.
	WorkerTakeHandlerPoolName = "worker_take_handler_pool"

	// The column that holds the name is this long.
	maxWorkerName        = 128
	maxWorkerFunctionIDs = 200
)

var (
	errPackageIDRequired = errors.New("packageId is required")
	errTooManyFunctions  = fmt.Errorf("at most %d functions", maxWorkerFunctionIDs)
	errWorkerNameTooLong = fmt.Errorf("at most %d bytes", maxWorkerName)
)

type (
	// WorkerTakeHandler gives the steps of pull packages to the workers that ask for them (ADR-0097).
	WorkerTakeHandler struct {
		Handler
		tasks *services.WorkerTaskService
	}
	// WorkerTakeHandlerFactory is a factory for creating WorkerTakeHandler actors
	WorkerTakeHandlerFactory HandlerFactory[*WorkerTakeHandler]
)

// NewWorkerTakeHandlerFactory creates the factory.
func NewWorkerTakeHandlerFactory(tasks *services.WorkerTaskService) *WorkerTakeHandlerFactory {
	return &WorkerTakeHandlerFactory{
		Factory: func() gen.ProcessBehavior { return &WorkerTakeHandler{tasks: tasks} },
	}
}

// HandlePost gives steps to a worker (POST /v1/worker/take)
// @Summary Take steps to do
// @Description A worker asks for steps of a package whose functions have the "pull" transport. With wait,
// @Description the reply comes when there is a step or the wait is over. Each step has a lease: the worker
// @Description sends the result or a heartbeat before it ends, or another worker gets the step. The values of
// @Description secrets are in the input. Needs a key with the worker scope for the package, or the write scope.
// @Tags workers
// @Accept json
// @Produce json
// @Param request body dtos.TakeWorkerTasksRequest true "What the worker can do"
// @Success 200 {object} dtos.TakeWorkerTasksResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/worker/take [post]
func (h *WorkerTakeHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var body dtos.TakeWorkerTasksRequest
	if err := h.BindJSON(w, r, &body); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	switch {
	case body.PackageID == "":
		return h.SendBadRequest(w, errPackageIDRequired, []string{"packageId"})
	case len(body.FunctionIDs) > maxWorkerFunctionIDs:
		return h.SendBadRequest(w, errTooManyFunctions, []string{"functionIds"})
	case len(body.Worker) > maxWorkerName:
		return h.SendBadRequest(w, errWorkerNameTooLong, []string{"worker"})
	}
	wait, err := parseWait(body.Wait)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"wait"})
	}
	lease, err := parseWait(body.Lease)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"lease"})
	}
	if !worksFor(r, body.PackageID) {
		return h.SendJSON(w, http.StatusForbidden, notThisPackage(body.PackageID))
	}

	sender := h.asyncSender()
	replyLater(w, r, func(w http.ResponseWriter, r *http.Request) {
		taken, lease, err := h.tasks.Take(r.Context(), sender, workertask.TakeRequest{
			PackageID: body.PackageID, FunctionIDs: body.FunctionIDs, Max: body.Max, Lease: lease, Worker: body.Worker,
		}, wait)
		if err != nil {
			if r.Context().Err() == nil {
				writeInternalError(w, "failed to take worker tasks", err)
			}
			return
		}
		reply := dtos.TakeWorkerTasksResponse{Lease: lease.String(), Tasks: make([]dtos.WorkerTaskDTO, 0, len(taken))}
		for _, task := range taken {
			reply.Tasks = append(reply.Tasks, workerTaskDTO(task))
		}
		if err := writeJSON(w, http.StatusOK, reply); err != nil {
			h.tasks.GiveBack(context.WithoutCancel(r.Context()), sender, taken)
		}
	})
	return nil
}

func workerTaskDTO(task services.TakenTask) dtos.WorkerTaskDTO {
	return dtos.WorkerTaskDTO{
		TaskID: strconv.FormatInt(task.ID, 10), LeaseToken: task.Lease, LeaseExpiresAt: task.FreeAt,
		PackageID: task.PackageID, FunctionID: task.FunctionID,
		WorkflowID: task.WorkflowID.String(), ExecID: task.ExecID.String(), StepKey: task.StepKey, Environment: task.Environment,
		Input: task.Input, Retry: task.Retry, Delivery: task.Deliveries, AcceptsFiles: task.AcceptsFiles,
	}
}

// asyncSender returns what sends messages after the actor is done with the request, when its own Send
// is refused.
func (h *Handler) asyncSender() workertask.Sender { return h.Node() }

// worksFor reports whether the key of the request may take the steps of a package. Without API keys
// anyone may.
func worksFor(r *http.Request, packageID string) bool {
	key, authenticated := APIKeyFromContext(r.Context())
	return !authenticated || key.WorksFor(packageID)
}

func notThisPackage(packageID string) dtos.ErrorResponse {
	return dtos.ErrorResponse{
		Message: fmt.Sprintf("this API key does not work for package %s", packageID), Code: Forbidden, Fields: EmptyFields,
	}
}

func writeInternalError(w http.ResponseWriter, message string, err error) {
	log.Error().Err(err).Msg(message)
	_ = writeJSON(w, http.StatusInternalServerError, dtos.ErrorResponse{Message: message, Code: InternalServerError, Fields: EmptyFields})
}

package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// ScheduleBackfillsHandlerName is the name of the schedule backfills handler.
	ScheduleBackfillsHandlerName = "schedule_backfills_handler"
	// ScheduleBackfillsHandlerPoolName is the name of the schedule backfills handler pool.
	ScheduleBackfillsHandlerPoolName = "schedule_backfills_handler_pool"
	// CancelBackfillHandlerName is the name of the cancel backfill handler.
	CancelBackfillHandlerName = "cancel_backfill_handler"
	// CancelBackfillHandlerPoolName is the name of the cancel backfill handler pool.
	CancelBackfillHandlerPoolName = "cancel_backfill_handler_pool"
)

type (
	// ScheduleBackfillsHandlerFactory is the factory for the schedule backfills handler.
	ScheduleBackfillsHandlerFactory HandlerFactory[*ScheduleBackfillsHandler]
	// ScheduleBackfillsHandler lists and creates the backfills of a schedule.
	ScheduleBackfillsHandler struct{ scheduleHandler }

	// CancelBackfillHandlerFactory is the factory for the cancel backfill handler.
	CancelBackfillHandlerFactory HandlerFactory[*CancelBackfillHandler]
	// CancelBackfillHandler stops a backfill.
	CancelBackfillHandler struct{ scheduleHandler }
)

// NewScheduleBackfillsHandlerFactory creates a new schedule backfills handler factory.
func NewScheduleBackfillsHandlerFactory(schedules services.ScheduleService) *ScheduleBackfillsHandlerFactory {
	return &ScheduleBackfillsHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &ScheduleBackfillsHandler{scheduleHandler{schedules: schedules}}
	}}
}

// NewCancelBackfillHandlerFactory creates a new cancel backfill handler factory.
func NewCancelBackfillHandlerFactory(schedules services.ScheduleService) *CancelBackfillHandlerFactory {
	return &CancelBackfillHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &CancelBackfillHandler{scheduleHandler{schedules: schedules}}
	}}
}

// HandleGet lists the backfills of a schedule (GET /v1/schemas/{schemaID}/schedule/backfills)
// @Summary List the backfills of a schedule
// @Description Returns the past periods that run or ran, latest first, also the ones the engine created to catch up
// @Tags schedules
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Success 200 {object} dtos.BackfillListResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/backfills [get]
func (h *ScheduleBackfillsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	backfills, err := h.schedules.Backfills(schemaIDOf(r))
	if err != nil {
		return h.sendError(w, err)
	}
	items := make([]dtos.BackfillDTO, len(backfills))
	for i, b := range backfills {
		items[i] = dtos.ToBackfillDTO(b)
	}
	return h.SendJSON(w, http.StatusOK, dtos.BackfillListResponse{Items: items})
}

// HandlePost runs a past period (POST /v1/schemas/{schemaID}/schedule/backfills)
// @Summary Run a past period
// @Description Starts one run for each time of the schedule in the period, oldest first. Times that already ran are left out unless rerun is set
// @Tags schedules
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param request body dtos.CreateBackfillRequest true "The period"
// @Success 202 {object} dtos.CreateBackfillResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/backfills [post]
func (h *ScheduleBackfillsHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.CreateBackfillRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	b, slots, err := h.schedules.Backfill(schemaIDOf(r), services.BackfillRequest{
		From: req.From, To: req.To, Rerun: req.Rerun, Concurrency: req.Concurrency,
	})
	if err != nil {
		return h.sendError(w, err)
	}
	h.wakeScheduler()
	return h.SendJSON(w, http.StatusAccepted, dtos.CreateBackfillResponse{Backfill: dtos.ToBackfillDTO(b), Slots: slots})
}

// HandlePost stops a backfill (POST /v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel)
// @Summary Cancel a backfill
// @Description Starts no more runs of the backfill. The runs that already started go on
// @Tags schedules
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param backfillID path string true "Backfill ID"
// @Success 200 {object} dtos.BackfillDTO
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel [post]
func (h *CancelBackfillHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	b, err := h.schedules.CancelBackfill(schemaIDOf(r), mux.Vars(r)["backfillID"])
	if err != nil {
		return h.sendError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToBackfillDTO(b))
}

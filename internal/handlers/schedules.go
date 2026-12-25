package handlers

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// SchedulesHandlerName is the name of the schedules list handler.
	SchedulesHandlerName = "schedules_handler"
	// SchedulesHandlerPoolName is the name of the schedules list handler pool.
	SchedulesHandlerPoolName = "schedules_handler_pool"
	// ScheduleHandlerName is the name of the schedule handler.
	ScheduleHandlerName = "schedule_handler"
	// ScheduleHandlerPoolName is the name of the schedule handler pool.
	ScheduleHandlerPoolName = "schedule_handler_pool"
	// ScheduleRunsHandlerName is the name of the schedule runs handler.
	ScheduleRunsHandlerName = "schedule_runs_handler"
	// ScheduleRunsHandlerPoolName is the name of the schedule runs handler pool.
	ScheduleRunsHandlerPoolName = "schedule_runs_handler_pool"
	// PauseScheduleHandlerName is the name of the pause schedule handler.
	PauseScheduleHandlerName = "pause_schedule_handler"
	// PauseScheduleHandlerPoolName is the name of the pause schedule handler pool.
	PauseScheduleHandlerPoolName = "pause_schedule_handler_pool"
	// ResumeScheduleHandlerName is the name of the resume schedule handler.
	ResumeScheduleHandlerName = "resume_schedule_handler"
	// ResumeScheduleHandlerPoolName is the name of the resume schedule handler pool.
	ResumeScheduleHandlerPoolName = "resume_schedule_handler_pool"
)

type (
	// scheduleHandler is what the handlers of schedules share.
	scheduleHandler struct {
		Handler
		schedules services.ScheduleService
	}

	// SchedulesHandlerFactory is the factory for the schedules list handler.
	SchedulesHandlerFactory HandlerFactory[*SchedulesHandler]
	// SchedulesHandler lists the schedules.
	SchedulesHandler struct{ scheduleHandler }

	// ScheduleHandlerFactory is the factory for the schedule handler.
	ScheduleHandlerFactory HandlerFactory[*ScheduleHandler]
	// ScheduleHandler returns the schedule of a schema.
	ScheduleHandler struct{ scheduleHandler }

	// ScheduleRunsHandlerFactory is the factory for the schedule runs handler.
	ScheduleRunsHandlerFactory HandlerFactory[*ScheduleRunsHandler]
	// ScheduleRunsHandler lists the runs of a schedule.
	ScheduleRunsHandler struct{ scheduleHandler }

	// PauseScheduleHandlerFactory is the factory for the pause schedule handler.
	PauseScheduleHandlerFactory HandlerFactory[*PauseScheduleHandler]
	// PauseScheduleHandler puts a schedule on hold.
	PauseScheduleHandler struct{ scheduleHandler }

	// ResumeScheduleHandlerFactory is the factory for the resume schedule handler.
	ResumeScheduleHandlerFactory HandlerFactory[*ResumeScheduleHandler]
	// ResumeScheduleHandler ends the hold of a schedule.
	ResumeScheduleHandler struct{ scheduleHandler }
)

// NewSchedulesHandlerFactory creates a new schedules list handler factory.
func NewSchedulesHandlerFactory(schedules services.ScheduleService) *SchedulesHandlerFactory {
	return &SchedulesHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &SchedulesHandler{scheduleHandler{schedules: schedules}}
	}}
}

// NewScheduleHandlerFactory creates a new schedule handler factory.
func NewScheduleHandlerFactory(schedules services.ScheduleService) *ScheduleHandlerFactory {
	return &ScheduleHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &ScheduleHandler{scheduleHandler{schedules: schedules}}
	}}
}

// NewScheduleRunsHandlerFactory creates a new schedule runs handler factory.
func NewScheduleRunsHandlerFactory(schedules services.ScheduleService) *ScheduleRunsHandlerFactory {
	return &ScheduleRunsHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &ScheduleRunsHandler{scheduleHandler{schedules: schedules}}
	}}
}

// NewPauseScheduleHandlerFactory creates a new pause schedule handler factory.
func NewPauseScheduleHandlerFactory(schedules services.ScheduleService) *PauseScheduleHandlerFactory {
	return &PauseScheduleHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &PauseScheduleHandler{scheduleHandler{schedules: schedules}}
	}}
}

// NewResumeScheduleHandlerFactory creates a new resume schedule handler factory.
func NewResumeScheduleHandlerFactory(schedules services.ScheduleService) *ResumeScheduleHandlerFactory {
	return &ResumeScheduleHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &ResumeScheduleHandler{scheduleHandler{schedules: schedules}}
	}}
}

// HandleGet lists the schedules (GET /v1/schedules)
// @Summary List schedules
// @Description Returns every schema with a cron trigger, whether it is paused and when it runs next
// @Tags schedules
// @Produce json
// @Success 200 {object} dtos.ScheduleListResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schedules [get]
func (h *SchedulesHandler) HandleGet(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	infos, err := h.schedules.List()
	if err != nil {
		return h.SendInternalError(w, err)
	}
	items := make([]dtos.ScheduleDTO, len(infos))
	for i := range infos {
		items[i] = toScheduleDTO(&infos[i])
	}
	return h.SendJSON(w, http.StatusOK, dtos.ScheduleListResponse{Items: items})
}

// HandleGet returns a schedule (GET /v1/schemas/{schemaID}/schedule)
// @Summary Get the schedule of a schema
// @Description Returns the cron trigger of a schema, whether it is paused and when it runs next
// @Tags schedules
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Success 200 {object} dtos.ScheduleDTO
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule [get]
func (h *ScheduleHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	info, err := h.schedules.Get(schemaIDOf(r))
	if err != nil {
		return h.sendError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, toScheduleDTO(info))
}

// HandleGet lists the runs of a schedule (GET /v1/schemas/{schemaID}/schedule/runs)
// @Summary List the runs of a schedule
// @Description Returns the runs a schedule started, queued or skipped, latest first, with the time each one stands for
// @Tags schedules
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param page query int false "Page number (default: 1)"
// @Param size query int false "Page size (default: 20, max: 100)"
// @Success 200 {object} dtos.ScheduleRunListResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/runs [get]
func (h *ScheduleRunsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), 1_000_000)
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	if size < 1 {
		size = 20
	}
	size = min(size, 100)

	runs, total, err := h.schedules.Runs(schemaIDOf(r), page, size)
	if err != nil {
		return h.sendError(w, err)
	}
	items := make([]dtos.ScheduleRunDTO, len(runs))
	for i, run := range runs {
		items[i] = dtos.ToScheduleRunDTO(run)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ScheduleRunListResponse{
		Items: items, Total: total, Page: page, Size: size, LastPage: max((total+size-1)/size, 1),
	})
}

// HandlePost pauses a schedule (POST /v1/schemas/{schemaID}/schedule/pause)
// @Summary Pause a schedule
// @Description Starts no more runs until the schedule is resumed. Runs in progress go on. Pausing twice changes nothing
// @Tags schedules
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param request body dtos.PauseScheduleRequest false "Optional reason"
// @Success 200 {object} dtos.ScheduleDTO
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/pause [post]
func (h *PauseScheduleHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.PauseScheduleRequest
	if err := h.BindJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	info, err := h.schedules.Pause(schemaIDOf(r), req.Reason)
	return h.sendChanged(w, info, err)
}

// HandlePost resumes a schedule (POST /v1/schemas/{schemaID}/schedule/resume)
// @Summary Resume a schedule
// @Description Starts running again from now on. With runMissed, the times that passed while it was paused run too, oldest first
// @Tags schedules
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param request body dtos.ResumeScheduleRequest false "Whether to run what was missed"
// @Success 200 {object} dtos.ScheduleDTO
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/schedule/resume [post]
func (h *ResumeScheduleHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.ResumeScheduleRequest
	if err := h.BindJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	info, err := h.schedules.Resume(schemaIDOf(r), req.RunMissed)
	return h.sendChanged(w, info, err)
}

func (h *scheduleHandler) sendChanged(w http.ResponseWriter, info *services.ScheduleInfo, err error) error {
	if err != nil {
		return h.sendError(w, err)
	}
	h.wakeScheduler()
	return h.SendJSON(w, http.StatusOK, toScheduleDTO(info))
}

// wakeScheduler makes the change take effect now. Without it the scheduler sees it at its next check.
func (h *Handler) wakeScheduler() {
	if err := h.Send(gen.Atom(actornames.CronSchedulerName), messaging.NewScheduleChangedMessage()); err != nil {
		h.Log().Warning("failed to wake the cron scheduler: %s", err)
	}
}

func (h *scheduleHandler) sendError(w http.ResponseWriter, err error) error {
	switch {
	case errors.Is(err, repositories.ErrGraphNotFound), errors.Is(err, services.ErrNoCronTrigger),
		errors.Is(err, repositories.ErrScheduleNotFound):
		return h.SendNotFound(w, err.Error(), []string{"schemaID"})
	case errors.Is(err, repositories.ErrBackfillNotFound):
		return h.SendNotFound(w, err.Error(), []string{"backfillID"})
	case errors.Is(err, services.ErrSchemaDisabled):
		return h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{Message: err.Error(), Code: WorkflowDisabled, Fields: []string{"schemaID"}})
	case errors.Is(err, services.ErrInvalidScheduleRequest):
		return h.SendBadRequest(w, err, EmptyFields)
	default:
		return h.SendInternalError(w, err)
	}
}

func toScheduleDTO(info *services.ScheduleInfo) dtos.ScheduleDTO {
	dto := dtos.ScheduleDTO{SchemaID: info.SchemaID, NextRuns: info.NextRuns}
	if info.Err != nil {
		dto.Error = info.Err.Error()
	}
	if info.Definition != nil {
		cfg := info.Definition.Config
		dto.Expression, dto.Timezone, dto.Overlap, dto.CatchUp = cfg.Expression, cfg.Timezone, cfg.Overlap, cfg.CatchUp
	}
	if info.State != nil {
		dto.Paused, dto.PausedAt, dto.PauseReason = info.State.Paused(), info.State.PausedAt, info.State.PauseReason
	}
	return dto
}

// schemaIDOf returns the schema in the path. The routes of schedules always have one.
func schemaIDOf(r *http.Request) string { return mux.Vars(r)["schemaID"] }

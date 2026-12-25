package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// AISpendHandler handles GET /v1/ai/spend
	AISpendHandler struct {
		Handler
		spent repositories.SpendRepository
	}
	// AISpendHandlerFactory is a factory for creating AISpendHandler actors
	AISpendHandlerFactory HandlerFactory[*AISpendHandler]
)

const (
	// AISpendHandlerName is the name of the AISpendHandler actor
	AISpendHandlerName = "ai_spend_handler"
	// AISpendHandlerPoolName is the name of the AISpendHandler pool
	AISpendHandlerPoolName = "ai_spend_handler_pool"

	defaultSpendGroups = 100
	maxSpendGroups     = 1000
	// maxSpendDays is the longest period of one report, a leap year.
	maxSpendDays = 366
)

// NewAISpendHandlerFactory creates a new AISpendHandlerFactory
func NewAISpendHandlerFactory(spent repositories.SpendRepository) *AISpendHandlerFactory {
	return &AISpendHandlerFactory{
		Factory: func() gen.ProcessBehavior { return &AISpendHandler{spent: spent} },
	}
}

// HandleGet handles GET /v1/ai/spend
// @Summary Show what AI nodes spent
// @Description Adds up what the model calls of a period cost, in US dollars, by workflow schema, day or a value of runMetadata. Days are in UTC
// @Tags workflows
// @Produce json
// @Param from query string false "First day, such as 2026-12-01 (default: the first of this month)"
// @Param to query string false "Last day, included (default: today)"
// @Param groupBy query string false "schema (default), day, or meta.NAME for a value of runMetadata"
// @Param schemaId query string false "Only runs of this schema"
// @Param meta.NAME query string false "Only runs with this value of runMetadata, for example meta.client=acme. One at most"
// @Param limit query int false "Most items to return (default: 100, max: 1000)"
// @Success 200 {object} dtos.AISpendResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/ai/spend [get]
func (h *AISpendHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	q, err := spendQuery(r.URL.Query(), time.Now())
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	report, err := h.spent.Report(q)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToAISpendResponse(q, report))
}

func spendQuery(params url.Values, now time.Time) (spend.ReportQuery, error) {
	first, _ := spend.Month(now)
	from, fromErr := queryDay(params, "from", first)
	to, toErr := queryDay(params, "to", spend.Day(now))
	if fromErr != nil || toErr != nil {
		return spend.ReportQuery{}, errors.New("from and to must be days, such as 2026-12-31")
	}
	if to.Before(from) || to.Sub(from) >= maxSpendDays*24*time.Hour {
		return spend.ReportQuery{}, errors.New("the period must have from 1 to 366 days")
	}
	q := spend.ReportQuery{From: from, Until: to.AddDate(0, 0, 1), SchemaID: params.Get("schemaId"), Limit: defaultSpendGroups}
	if value := params.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > maxSpendGroups {
			return spend.ReportQuery{}, errors.New("limit must be from 1 to 1000")
		}
		q.Limit = limit
	}
	switch group := params.Get("groupBy"); group {
	case "", string(spend.BySchema):
		q.GroupBy = spend.BySchema
	case string(spend.ByDay):
		q.GroupBy = spend.ByDay
	default:
		name, isMetadata := strings.CutPrefix(group, metadataPrefix)
		if !isMetadata || !internalworkflow.IsRunMetadataName(name) {
			return spend.ReportQuery{}, errors.New("groupBy must be schema, day or meta.NAME")
		}
		q.GroupBy, q.GroupName = spend.ByMetadata, name
	}
	metadata, err := queryMetadata(params)
	if err != nil {
		return spend.ReportQuery{}, err
	}
	// The spend is kept for each value on its own, so two of them cannot be combined.
	if len(metadata) > 1 || len(metadata) == 1 && q.GroupBy == spend.ByMetadata {
		return spend.ReportQuery{}, errors.New("only one meta.NAME can be used, to filter or to group")
	}
	for name, value := range metadata {
		q.MetadataName, q.MetadataValue = name, value
	}
	return q, nil
}

// queryDay reads a day in UTC. A missing one is the fallback.
func queryDay(params url.Values, key string, fallback time.Time) (time.Time, error) {
	value := params.Get(key)
	if value == "" {
		return fallback, nil
	}
	return time.Parse(time.DateOnly, value)
}

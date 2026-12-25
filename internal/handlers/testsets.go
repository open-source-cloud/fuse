package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/testset"
)

// Names of the test set handlers. The pool of a handler has its name and PoolSuffix.
const (
	TestSetsHandlerName        = "test_sets_handler"
	TestSetHandlerName         = "test_set_handler"
	TestExamplesHandlerName    = "test_examples_handler"
	TestExampleHandlerName     = "test_example_handler"
	TestRunsHandlerName        = "test_runs_handler"
	TestRunHandlerName         = "test_run_handler"
	TestRunResultsHandlerName  = "test_run_results_handler"
	TestRunCancelHandlerName   = "test_run_cancel_handler"
	TestRunCompareHandlerName  = "test_run_compare_handler"
	TestSetHandlerPoolSuffix   = "_pool"
	maxTestSetRequestBytes     = 4 << 20
	maxTestExamplesRequestSize = 32 << 20
	defaultTestSetPage         = 50
	maxTestSetPage             = 200
)

// TestSetService is what the handlers need from testset.Service.
type TestSetService interface {
	SaveSet(ctx context.Context, set *testset.TestSet) (*testset.TestSet, error)
	FindSet(ctx context.Context, id string) (*testset.TestSet, error)
	ListSets() ([]*testset.TestSet, error)
	DeleteSet(ctx context.Context, id string) error
	SaveExamples(ctx context.Context, setID string, examples []testset.Example) ([]string, error)
	ListExamples(ctx context.Context, setID string, offset, limit int) (*testset.Page[testset.Example], error)
	DeleteExample(setID, exampleID string) error
	StartRun(ctx context.Context, setID string, req testset.RunRequest) (*testset.Run, error)
	ListRuns(setID string) ([]*testset.Run, error)
	FindRun(ctx context.Context, runID string) (*testset.RunReport, error)
	ListResults(ctx context.Context, runID string, status testset.ResultStatus, offset, limit int) (*testset.Page[testset.ExampleResult], error)
	CancelRun(ctx context.Context, runID string) (*testset.RunReport, error)
	Compare(ctx context.Context, baseID, candidateID string) (*testset.Comparison, error)
}

// TestSetHandlers has the factory of each test set handler, by handler name (ADR-0083).
type TestSetHandlers map[string]gen.ProcessFactory

// NewTestSetHandlers creates the test set handlers.
func NewTestSetHandlers(service TestSetService, environments services.EnvironmentService) TestSetHandlers {
	base := testSetHandler{service: service}
	return TestSetHandlers{
		TestSetsHandlerName:       func() gen.ProcessBehavior { return &TestSetsHandler{base} },
		TestSetHandlerName:        func() gen.ProcessBehavior { return &TestSetHandler{base} },
		TestExamplesHandlerName:   func() gen.ProcessBehavior { return &TestExamplesHandler{base} },
		TestExampleHandlerName:    func() gen.ProcessBehavior { return &TestExampleHandler{base} },
		TestRunsHandlerName:       func() gen.ProcessBehavior { return &TestRunsHandler{base, environments} },
		TestRunHandlerName:        func() gen.ProcessBehavior { return &TestRunHandler{base} },
		TestRunResultsHandlerName: func() gen.ProcessBehavior { return &TestRunResultsHandler{base} },
		TestRunCancelHandlerName:  func() gen.ProcessBehavior { return &TestRunCancelHandler{base} },
		TestRunCompareHandlerName: func() gen.ProcessBehavior { return &TestRunCompareHandler{base} },
	}
}

type testSetHandler struct {
	Handler
	service TestSetService
}

// send answers with v, or with the status that fits the error.
func (h *testSetHandler) send(w http.ResponseWriter, status int, v any, err error) error {
	switch {
	case err == nil:
		return h.SendJSON(w, status, v)
	case errors.Is(err, testset.ErrInvalid):
		return h.SendBadRequest(w, err, EmptyFields)
	case errors.Is(err, testset.ErrNotFound):
		return h.SendNotFound(w, "test set, example or run not found", EmptyFields)
	case errors.Is(err, repositories.ErrGraphNotFound), errors.Is(err, repositories.ErrSchemaVersionNotFound):
		return h.SendNotFound(w, "the workflow of the test set, or its version, was not found", []string{"schemaId"})
	default:
		return h.SendInternalError(w, err)
	}
}

// bind reads the request body. A field that does not exist is an error, since a typing mistake such as
// "override" would otherwise run a test that changes nothing.
func (h *testSetHandler) bind(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}

func (h *testSetHandler) param(r *http.Request, name string) string {
	value, _ := h.GetPathParam(r, name) // the route has it
	return value
}

func (h *testSetHandler) page(r *http.Request) (offset, limit int, err error) {
	query := r.URL.Query()
	number := func(name string, fallback, lowest, highest int) int {
		text := query.Get(name)
		if text == "" {
			return fallback
		}
		n, parseErr := strconv.Atoi(text)
		if parseErr != nil || n < lowest || n > highest {
			err = fmt.Errorf("%s must be a number from %d to %d", name, lowest, highest)
		}
		return n
	}
	offset = number("offset", 0, 0, testset.MaxExamples)
	limit = number("limit", defaultTestSetPage, 1, maxTestSetPage)
	return offset, limit, err
}

// TestSetList is a list of test sets.
type TestSetList struct {
	Items []*testset.TestSet `json:"items"`
}

// TestExamplesRequest has the examples to save.
type TestExamplesRequest struct {
	Examples []testset.Example `json:"examples"`
}

// TestExamplesResponse has the ids of the saved examples, in the order they were sent.
type TestExamplesResponse struct {
	IDs []string `json:"ids"`
}

// TestRunList is a list of test runs.
type TestRunList struct {
	Items []*testset.Run `json:"items"`
}

// TestSetsHandler lists the test sets.
type TestSetsHandler struct {
	testSetHandler
}

// HandleGet list test sets (GET /v1/test-sets)
// @Summary List test sets
// @Description List every test set, without its mocks
// @Tags test sets
// @Accept json
// @Produce json
// @Success 200 {object} TestSetList
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets [get]
func (h *TestSetsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, _ *http.Request) error {
	sets, err := h.service.ListSets()
	return h.send(w, http.StatusOK, TestSetList{Items: sets}, err)
}

// TestSetHandler handles one test set.
type TestSetHandler struct {
	testSetHandler
}

// HandleGet get a test set (GET /v1/test-sets/{testSetID})
// @Summary Get a test set
// @Description Get what a test set tests, its checks and its mocks
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Success 200 {object} testset.TestSet
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID} [get]
func (h *TestSetHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	set, err := h.service.FindSet(r.Context(), h.param(r, "testSetID"))
	return h.send(w, http.StatusOK, set, err)
}

// HandlePut create or replace a test set (PUT /v1/test-sets/{testSetID})
// @Summary Create or replace a test set
// @Description Save which step or workflow to test, and the checks that score it. The id in the path is the one that counts. The examples stay.
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Param body body testset.TestSet true "Test set"
// @Success 200 {object} testset.TestSet
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID} [put]
func (h *TestSetHandler) HandlePut(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var set testset.TestSet
	if err := h.bind(w, r, maxTestSetRequestBytes, &set); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	set.ID = h.param(r, "testSetID")
	saved, err := h.service.SaveSet(r.Context(), &set)
	return h.send(w, http.StatusOK, saved, err)
}

// HandleDelete delete a test set (DELETE /v1/test-sets/{testSetID})
// @Summary Delete a test set
// @Description Delete a test set with its examples and runs
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Success 200 {object} map[string]string
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID} [delete]
func (h *TestSetHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	id := h.param(r, "testSetID")
	err := h.service.DeleteSet(r.Context(), id)
	return h.send(w, http.StatusOK, map[string]string{"testSetId": id, "code": "OK"}, err)
}

// TestExamplesHandler handles the examples of a test set.
type TestExamplesHandler struct {
	testSetHandler
}

// HandleGet list examples (GET /v1/test-sets/{testSetID}/examples)
// @Summary List examples
// @Description List the examples of a test set in the order they were added
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Param offset query int false "How many to skip"
// @Param limit query int false "How many to return, 1 to 200. 50 when missing"
// @Success 200 {object} testset.Page[testset.Example]
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID}/examples [get]
func (h *TestExamplesHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	offset, limit, err := h.page(r)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"offset", "limit"})
	}
	page, err := h.service.ListExamples(r.Context(), h.param(r, "testSetID"), offset, limit)
	return h.send(w, http.StatusOK, page, err)
}

// HandlePut save examples (PUT /v1/test-sets/{testSetID}/examples)
// @Summary Save examples
// @Description Add up to 500 examples, or replace the ones with the same id
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Param body body TestExamplesRequest true "Examples"
// @Success 200 {object} TestExamplesResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID}/examples [put]
func (h *TestExamplesHandler) HandlePut(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req TestExamplesRequest
	if err := h.bind(w, r, maxTestExamplesRequestSize, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	ids, err := h.service.SaveExamples(r.Context(), h.param(r, "testSetID"), req.Examples)
	return h.send(w, http.StatusOK, TestExamplesResponse{IDs: ids}, err)
}

// TestExampleHandler deletes one example.
type TestExampleHandler struct {
	testSetHandler
}

// HandleDelete delete an example (DELETE /v1/test-sets/{testSetID}/examples/{exampleID})
// @Summary Delete an example
// @Description Delete an example. Past runs keep its result
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Param exampleID path string true "Example id"
// @Success 200 {object} map[string]string
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID}/examples/{exampleID} [delete]
func (h *TestExampleHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	id := h.param(r, "exampleID")
	err := h.service.DeleteExample(h.param(r, "testSetID"), id)
	return h.send(w, http.StatusOK, map[string]string{"exampleId": id, "code": "OK"}, err)
}

// TestRunsHandler handles the runs of a test set.
type TestRunsHandler struct {
	testSetHandler
	environments services.EnvironmentService
}

// HandleGet list test runs (GET /v1/test-sets/{testSetID}/runs)
// @Summary List test runs
// @Description List the runs of a test set, newest first
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Success 200 {object} TestRunList
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID}/runs [get]
func (h *TestRunsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	runs, err := h.service.ListRuns(h.param(r, "testSetID"))
	return h.send(w, http.StatusOK, TestRunList{Items: runs}, err)
}

// HandlePost run a test set (POST /v1/test-sets/{testSetID}/runs)
// @Summary Run a test set
// @Description Run every example in the background, with a version of the workflow and other inputs for its steps. The run calls the models for real, so it costs money
// @Tags test sets
// @Accept json
// @Produce json
// @Param testSetID path string true "Test set id"
// @Param body body testset.RunRequest true "What to try"
// @Success 202 {object} testset.Run
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-sets/{testSetID}/runs [post]
func (h *TestRunsHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req testset.RunRequest
	if err := h.bind(w, r, maxTestSetRequestBytes, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	if req.Environment != "" && !h.environments.IsValid(req.Environment) {
		return h.SendBadRequest(w, fmt.Errorf("unknown environment %q", req.Environment), []string{"environment"})
	}
	run, err := h.service.StartRun(r.Context(), h.param(r, "testSetID"), req)
	return h.send(w, http.StatusAccepted, run, err)
}

// TestRunHandler handles one test run.
type TestRunHandler struct {
	testSetHandler
}

// HandleGet get a test run (GET /v1/test-runs/{runID})
// @Summary Get a test run
// @Description Get the state of a run and its score so far
// @Tags test sets
// @Accept json
// @Produce json
// @Param runID path string true "Run id"
// @Success 200 {object} testset.RunReport
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-runs/{runID} [get]
func (h *TestRunHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	report, err := h.service.FindRun(r.Context(), h.param(r, "runID"))
	return h.send(w, http.StatusOK, report, err)
}

// TestRunResultsHandler lists what each example gave.
type TestRunResultsHandler struct {
	testSetHandler
}

// HandleGet list the results of a test run (GET /v1/test-runs/{runID}/results)
// @Summary List the results of a test run
// @Description List the answer and the expected value of each example
// @Tags test sets
// @Accept json
// @Produce json
// @Param runID path string true "Run id"
// @Param status query string false "Only the examples with this status" Enums(pending, passed, failed, error)
// @Param offset query int false "How many to skip"
// @Param limit query int false "How many to return, 1 to 200. 50 when missing"
// @Success 200 {object} testset.Page[testset.ExampleResult]
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-runs/{runID}/results [get]
func (h *TestRunResultsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	offset, limit, err := h.page(r)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"offset", "limit"})
	}
	status := testset.ResultStatus(r.URL.Query().Get("status"))
	page, err := h.service.ListResults(r.Context(), h.param(r, "runID"), status, offset, limit)
	return h.send(w, http.StatusOK, page, err)
}

// TestRunCancelHandler cancels a test run.
type TestRunCancelHandler struct {
	testSetHandler
}

// HandlePost cancel a test run (POST /v1/test-runs/{runID}/cancel)
// @Summary Cancel a test run
// @Description Stop a run. The examples already tried keep their results. A run that has ended does not change
// @Tags test sets
// @Accept json
// @Produce json
// @Param runID path string true "Run id"
// @Success 200 {object} testset.RunReport
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-runs/{runID}/cancel [post]
func (h *TestRunCancelHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	report, err := h.service.CancelRun(r.Context(), h.param(r, "runID"))
	return h.send(w, http.StatusOK, report, err)
}

// TestRunCompareHandler compares two test runs.
type TestRunCompareHandler struct {
	testSetHandler
}

// HandleGet compare two test runs (GET /v1/test-runs/{runID}/compare/{otherID})
// @Summary Compare two test runs
// @Description Score two runs of a test set on the examples both of them tried, and list the examples fixed and broken by the second one
// @Tags test sets
// @Accept json
// @Produce json
// @Param runID path string true "Run id"
// @Param otherID path string true "Id of the run to compare with"
// @Success 200 {object} testset.Comparison
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/test-runs/{runID}/compare/{otherID} [get]
func (h *TestRunCompareHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	comparison, err := h.service.Compare(r.Context(), h.param(r, "runID"), h.param(r, "otherID"))
	return h.send(w, http.StatusOK, comparison, err)
}

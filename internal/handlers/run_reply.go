package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/rs/zerolog/log"
)

const (
	// InvalidInput is the error code for data that does not fit what a workflow declares.
	InvalidInput = "INVALID_INPUT"
	// UnsupportedMediaType is the error code for a body that is not JSON.
	UnsupportedMediaType = "UNSUPPORTED_MEDIA_TYPE"
	// PayloadTooLarge is the error code for a body over the size limit.
	PayloadTooLarge = "PAYLOAD_TOO_LARGE"
	// MethodNotAllowed is the error code for a method a webhook does not serve.
	MethodNotAllowed = "METHOD_NOT_ALLOWED"
	// WorkflowFailed is the error code a webhook answers with when its workflow failed.
	WorkflowFailed = "WORKFLOW_FAILED"

	contentTypeHeader = "Content-Type"
	applicationJSON   = "application/json"
)

// errInvalidWait is returned for a wait that is not a duration.
var errInvalidWait = errors.New(`wait must be a duration such as "10s"`)

// parseWait reads how long a caller wants to wait. Empty means not at all.
func parseWait(text string) (time.Duration, error) {
	if text == "" {
		return 0, nil
	}
	wait, err := time.ParseDuration(text)
	if err != nil || wait < 0 {
		return 0, errInvalidWait
	}
	return wait, nil
}

// resultAddress is where the result of an execution is read. It is complete when PUBLIC_URL is set.
func resultAddress(cfg *config.Config, workflowID string) string {
	base := cfg.Server.PublicURL
	if base == "" {
		base = cfg.Server.BasePath
	}
	return strings.TrimRight(base, "/") + "/v1/workflows/" + url.PathEscape(workflowID) + "/result"
}

// invalidInput answers with everything that is wrong with a request.
func invalidInput(problems datamodel.Problems) dtos.ErrorResponse {
	fields := make([]string, len(problems))
	for i, problem := range problems {
		fields[i] = problem.Field
	}
	return dtos.ErrorResponse{
		Message:  "the request does not fit what the workflow accepts: " + problems.Error(),
		Code:     InvalidInput,
		Fields:   fields,
		Problems: problems,
	}
}

func tooLargeError(limit int64) dtos.ErrorResponse {
	return dtos.ErrorResponse{
		Message: fmt.Sprintf("the body is over the limit of %d bytes", limit), Code: PayloadTooLarge, Fields: EmptyFields,
	}
}

// runResult is the state of an execution as the API shows it.
func runResult(run *runwait.Run, address string) dtos.WorkflowResultResponse {
	result := dtos.WorkflowResultResponse{
		SchemaID:   run.SchemaID,
		WorkflowID: run.WorkflowID,
		Status:     run.State.String(),
		Output:     run.Result,
		Error:      run.Error,
	}
	if run.Response != nil {
		result.Output = run.Response.Body
	}
	if !run.Answered() {
		result.ResultURL = address
	}
	return result
}

// webhookReply gives a webhook caller the result of the workflow. The reason of a failure stays in
// the trace: the caller may be anyone, and it can hold internal details.
func webhookReply(w http.ResponseWriter, cfg *internalworkflow.WebhookReply, run *runwait.Run, address string) error {
	switch {
	case run.Response != nil:
		return writeResponse(w, run.Response)
	case run.State == internalworkflow.StateFinished:
		status := cfg.Status
		if status == 0 {
			status = http.StatusOK
		}
		return writeResponse(w, &internalworkflow.Response{Status: status, Headers: cfg.Headers, Body: run.Result, HasBody: true})
	case run.State.IsTerminal():
		return writeJSON(w, http.StatusInternalServerError, dtos.WebhookFailure{
			Message: "The workflow did not finish.", Code: WorkflowFailed, WorkflowID: run.WorkflowID,
		})
	}
	w.Header().Set("Location", address)
	return writeJSON(w, http.StatusAccepted, runResult(run, address))
}

// writeResponse writes the reply of a workflow: JSON, or plain text when the workflow says that its
// text has another content type.
func writeResponse(w http.ResponseWriter, response *internalworkflow.Response) error {
	for name, value := range response.Headers {
		if internalworkflow.IsReplyHeader(name, value) {
			w.Header().Set(name, value)
		}
	}
	if response.Status == http.StatusNoContent || response.Status == http.StatusNotModified {
		w.WriteHeader(response.Status)
		return nil
	}
	contentType := w.Header().Get(contentTypeHeader)
	if text, isText := response.Body.(string); isText && contentType != "" && !isJSONType(contentType) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(response.Status)
		_, err := io.WriteString(w, text) //nolint:gosec // the workflow author chooses the body and its content type
		return err
	}
	if contentType == "" || !isJSONType(contentType) {
		w.Header().Set(contentTypeHeader, applicationJSON)
	}
	body, err := json.Marshal(response.Body)
	if err != nil {
		return writeJSON(w, http.StatusInternalServerError, internalError())
	}
	w.WriteHeader(response.Status)
	_, err = w.Write(body)
	return err
}

// writeWaitError answers when the execution could not be read.
func writeWaitError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil:
		// The caller is gone.
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		_ = writeJSON(w, http.StatusNotFound, dtos.ErrorResponse{Message: "workflow not found", Code: EntityNotFound, Fields: EmptyFields})
	default:
		log.Error().Err(err).Msg("failed to read the result of a workflow")
		_ = writeJSON(w, http.StatusInternalServerError, internalError())
	}
}

func internalError() dtos.ErrorResponse {
	return dtos.ErrorResponse{Message: "Internal server error", Code: InternalServerError, Fields: EmptyFields}
}

// notStarted is an execution that is not stored yet: a request with the same idempotency key is still
// saving it.
func notStarted(schemaID, workflowID string) *runwait.Run {
	return &runwait.Run{SchemaID: schemaID, WorkflowID: workflowID, State: internalworkflow.StateUntriggered}
}

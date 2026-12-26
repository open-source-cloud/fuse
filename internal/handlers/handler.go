package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/go-playground/validator/v10"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"

	"github.com/open-source-cloud/fuse/internal/dtos"
)

var (
	// ErrQueryParamNotFound is returned when a query param is not found
	ErrQueryParamNotFound = errors.New("query param not found")
	// ErrQueryParamEmpty is returned when a query param is empty
	ErrQueryParamEmpty = errors.New("query param is empty")
	// ErrPathParamNotFound is returned when a path param is not found
	ErrPathParamNotFound = errors.New("path param not found")
)

const (
	// BadRequest is the error code for bad requests
	BadRequest string = "BAD_REQUEST"
	// InternalServerError is the error code for internal server errors
	InternalServerError string = "INTERNAL_SERVER_ERROR"
	// EntityNotFound is the error code for a resource not found
	EntityNotFound string = "ENTITY_NOT_FOUND"
	// ApprovalRequired is the error code for a step that only a person can answer
	ApprovalRequired string = "APPROVAL_REQUIRED"
	// WorkflowEnded is the error code for a cancel of a workflow that already ended
	WorkflowEnded string = "WORKFLOW_ENDED"
	// WorkflowDisabled is the error code for a new execution of a workflow that is turned off
	WorkflowDisabled string = "WORKFLOW_DISABLED"
	// WorkflowInUse is the error code for deleting a workflow that others start
	WorkflowInUse string = "WORKFLOW_IN_USE"
	// PackageInUse is the error code for deleting a package that workflows need
	PackageInUse string = "PACKAGE_IN_USE"
	// WorkflowUndone is the error code for a retry of a workflow whose steps were undone
	WorkflowUndone string = "WORKFLOW_UNDONE"
)

// EmptyFields use it when you want to send empty fields to the client
var EmptyFields = []string{}

type (
	// HandlerFactory defines the factory type that all Handler Factories must implement
	HandlerFactory[T gen.ProcessBehavior] struct {
		Factory func() gen.ProcessBehavior
	}
	// Handler is the base handler for all handlers that implement the WebWorker interface from Ergo
	// It provides a base implementation for all handlers that need to interact with the HTTP server
	Handler struct {
		act.WebWorker
	}
)

// BindJSON binds a JSON request to the given struct
func (h *Handler) BindJSON(_ http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

// SendJSON sends a JSON response to the client
func (h *Handler) SendJSON(w http.ResponseWriter, status int, v interface{}) error {
	return writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS, QUERY")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Accept", "application/json")

	body, err := json.Marshal(v)
	if err != nil {
		log.Printf("failed to marshal response of type %T: %q", v, err.Error()) //nolint:gosec // G706: a type name and a json error, no response data
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"message": "%s", "code": "%s"}`, err.Error(), InternalServerError)
		return err
	}

	w.WriteHeader(status)
	_, err = w.Write(body)
	if err != nil {
		log.Println("failed to write response", err)
		return err
	}

	return nil
}

// GetQueryParam gets a query param from the request
func (h *Handler) GetQueryParam(r *http.Request, key string) (string, error) {
	values, ok := r.URL.Query()[key]
	if !ok {
		return "", ErrQueryParamNotFound
	}
	if len(values) == 0 {
		return "", ErrQueryParamEmpty
	}
	return values[0], nil
}

// GetPathParam gets a path param from the request
func (h *Handler) GetPathParam(r *http.Request, key string) (string, error) {
	vars := mux.Vars(r)
	value, ok := vars[key]
	if !ok {
		return "", ErrPathParamNotFound
	}
	return value, nil
}

// SendInternalError sends 500 status code to client
func (h *Handler) SendInternalError(w http.ResponseWriter, err error) error {
	h.Log().Error("sending internal error to client: %v", err)
	return h.SendJSON(w, http.StatusInternalServerError, dtos.ErrorResponse{
		Message: "Internal server error",
		Code:    InternalServerError,
		Fields:  EmptyFields,
	})
}

// SendBadRequest sends 400 status code to client
func (h *Handler) SendBadRequest(w http.ResponseWriter, err error, fields []string) error {
	h.Log().Info("sending bad request to client: %v", err)
	message := strings.Join(fields, "; ")
	if err != nil {
		message = fmt.Sprintf("failed to read request: %s", err)
	}
	return h.SendJSON(w, http.StatusBadRequest, dtos.BadRequestError{
		Message: message,
		Code:    BadRequest,
		Fields:  fields,
	})
}

// SendNotFound sends 404 status code to client
func (h *Handler) SendNotFound(w http.ResponseWriter, msg string, fields []string) error {
	h.Log().Info("sending not found to client: %s", msg)
	return h.SendJSON(w, http.StatusNotFound, dtos.NotFoundError{
		Message: msg,
		Code:    EntityNotFound,
		Fields:  fields,
	})
}

// SendValidationErr returns a 400 with a mapping from validator.Validation errors to a error response
func (h *Handler) SendValidationErr(w http.ResponseWriter, err error) error {
	h.Log().Info("sending validation to client: %v", err)
	fields := h.mapErrorToFields(err)
	return h.SendJSON(w, http.StatusBadRequest, dtos.ValidationErrorResponse{
		Message: "validation failed, please check the sent request and the schema",
		Code:    BadRequest,
		Fields:  fields,
	})
}

// mapErrorToFields map validator.ValidationErrors to array of strings
func (h *Handler) mapErrorToFields(err error) []string {
	if err == nil {
		return EmptyFields
	}

	var validations validator.ValidationErrors
	if !errors.As(err, &validations) {
		h.Log().Warning("failed to unmarshal validation fields: %v", err)
		return []string{err.Error()}
	}

	fields := make([]string, len(validations))

	for i, err := range validations {
		fields[i] = err.Error()
	}

	return fields
}

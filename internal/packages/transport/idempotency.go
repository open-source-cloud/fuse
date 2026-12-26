package transport

import (
	"net/http"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// IdempotencyHeader is the usual name of the header by which a service tells that a request was sent
	// before, so that it does not do the work twice.
	IdempotencyHeader = "Idempotency-Key"
	// InputIdempotencyHeader is the input of HTTP functions that names another header, or IdempotencyNone.
	InputIdempotencyHeader = "idempotencyHeader"
	// IdempotencyNone sends no key.
	IdempotencyNone = "none"
)

// IdempotencyHeaderParameter describes InputIdempotencyHeader.
func IdempotencyHeaderParameter() workflow.ParameterSchema {
	return workflow.ParameterSchema{
		Name: InputIdempotencyHeader, Type: "string",
		Description: "Header that carries the key of the step in POST and PATCH requests, the same when the step runs again, so that the service does the work once. Some services use another name, such as X-Idempotency-Key. \"none\" sends no key",
		Default:     IdempotencyHeader,
	}
}

// StepKeyHeader returns the header that a request of a step gets, or false when it gets none: a request
// that changes nothing when repeated, a node that turned it off, or a header that is already there.
func StepKeyHeader(execInfo *workflow.ExecutionInfo, method string, has func(name string) bool) (name string, ok bool) {
	if execInfo.StepKey == "" || (!strings.EqualFold(method, http.MethodPost) && !strings.EqualFold(method, http.MethodPatch)) {
		return "", false
	}
	if execInfo.Input != nil {
		name = strings.TrimSpace(execInfo.Input.GetStr(InputIdempotencyHeader))
	}
	if name == "" {
		name = IdempotencyHeader
	}
	if strings.EqualFold(name, IdempotencyNone) || has(name) {
		return "", false
	}
	return name, true
}

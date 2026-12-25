package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/go-playground/validator/v10"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/openapi"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// ImportOpenAPIPackageHandlerName is the name of the OpenAPI import handler
	ImportOpenAPIPackageHandlerName = "import_openapi_package_handler"
	// ImportOpenAPIPackageHandlerPoolName is the name of the OpenAPI import handler pool
	ImportOpenAPIPackageHandlerPoolName = "import_openapi_package_handler_pool"
)

var errOpenAPISpecRequired = errors.New("spec or specUrl is required")

// maxOpenAPIRequestBytes leaves room for JSON string escaping and the other fields around an
// inline spec; the decoded document is checked against services.MaxOpenAPIDocumentBytes.
const maxOpenAPIRequestBytes = 2*services.MaxOpenAPIDocumentBytes + 1<<20

type (
	// ImportOpenAPIPackageHandlerFactory is the factory for the OpenAPI import handler
	ImportOpenAPIPackageHandlerFactory HandlerFactory[*ImportOpenAPIPackageHandler]

	// ImportOpenAPIPackageHandler turns an OpenAPI document into a package of rest functions
	ImportOpenAPIPackageHandler struct {
		Handler
		importService services.OpenAPIImportService
	}
)

// NewImportOpenAPIPackageHandler creates a new OpenAPI import handler factory
func NewImportOpenAPIPackageHandler(importService services.OpenAPIImportService) *ImportOpenAPIPackageHandlerFactory {
	return &ImportOpenAPIPackageHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ImportOpenAPIPackageHandler{importService: importService}
		},
	}
}

// HandlePost handles POST /v1/packages/openapi
// @Summary Import a package from an OpenAPI document
// @Description Converts an OpenAPI 3.0 or 3.1 document into a package with one "rest" function per operation, which calls the API directly. Send the document in spec or a URL in specUrl.
// @Tags packages
// @Accept json
// @Produce json
// @Param request body dtos.ImportOpenAPIRequest true "OpenAPI document and options"
// @Success 200 {object} dtos.ImportOpenAPIResponse "Converted (dryRun)"
// @Success 201 {object} dtos.ImportOpenAPIResponse "Converted and saved"
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Router /v1/packages/openapi [post]
func (h *ImportOpenAPIPackageHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received openapi import request from: %v remoteAddr: %s", from, r.RemoteAddr)

	var req dtos.ImportOpenAPIRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxOpenAPIRequestBytes)
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	spec, err := specBytes(req.Spec)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"spec"})
	}
	if len(spec) == 0 && req.SpecURL == "" {
		return h.SendBadRequest(w, errOpenAPISpecRequired, []string{"spec", "specUrl"})
	}

	result, err := h.importService.Import(r.Context(), services.OpenAPIImport{
		Spec:       spec,
		SpecURL:    req.SpecURL,
		PackageID:  req.PackageID,
		BaseURL:    req.BaseURL,
		Operations: req.Operations,
		DryRun:     req.DryRun,
	})
	if err != nil {
		switch {
		case errors.Is(err, openapi.ErrInvalidDocument), errors.Is(err, services.ErrOpenAPIFetch):
			return h.SendBadRequest(w, err, []string{"spec"})
		case errors.Is(err, packages.ErrReservedPackageID):
			return h.SendBadRequest(w, err, []string{"packageId"})
		case errors.Is(err, openapi.ErrNoOperations):
			fields := []string{"operations"}
			if result != nil {
				for _, s := range result.Skipped {
					fields = append(fields, s.Method+" "+s.Path+": "+s.Reason)
				}
			}
			return h.SendBadRequest(w, err, fields)
		case errors.As(err, &validator.ValidationErrors{}):
			return h.SendValidationErr(w, err)
		}
		return h.SendInternalError(w, err)
	}

	if !req.DryRun {
		tellPeers(h, cluster.NoticePackageSaved)
	}
	status, message := http.StatusCreated, "Package imported from OpenAPI"
	if req.DryRun {
		status, message = http.StatusOK, "Package converted from OpenAPI (dry run, not saved)"
	}
	return h.SendJSON(w, status, dtos.ImportOpenAPIResponse{
		Message: message,
		Saved:   !req.DryRun,
		Package: dtos.ToPackageDTO(result.Package),
		Skipped: dtos.ToSkippedOperationDTOs(result.Skipped),
	})
}

// specBytes accepts the document as a JSON object or as a string holding JSON or YAML.
func specBytes(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []byte(text), nil
	}
	return trimmed, nil
}

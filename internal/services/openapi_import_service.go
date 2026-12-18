package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/openapi"
)

const (
	openAPIFetchTimeout = 15 * time.Second
	maxOpenAPIRedirects = 5
	// MaxOpenAPIDocumentBytes bounds an OpenAPI document, inline or downloaded.
	MaxOpenAPIDocumentBytes = 20 << 20
)

// ErrOpenAPIFetch is returned when the document at SpecURL cannot be downloaded.
var ErrOpenAPIFetch = errors.New("openapi: fetch document")

type (
	// OpenAPIImport is a request to turn an OpenAPI document into a package.
	OpenAPIImport struct {
		// Spec is the document itself (JSON or YAML). When empty, it is downloaded from SpecURL.
		Spec       []byte
		SpecURL    string
		PackageID  string
		BaseURL    string
		Operations []string
		// DryRun converts without saving or registering the package.
		DryRun bool
	}

	// OpenAPIImportService converts OpenAPI documents into packages of rest functions.
	OpenAPIImportService interface {
		Import(ctx context.Context, req OpenAPIImport) (*openapi.Result, error)
	}

	// DefaultOpenAPIImportService saves converted packages through the PackageService, so they are
	// persisted and registered like any package sent to PUT /v1/packages.
	DefaultOpenAPIImportService struct {
		packageService PackageService
		httpClient     *http.Client
	}
)

// NewOpenAPIImportService returns a new OpenAPIImportService
func NewOpenAPIImportService(packageService PackageService) OpenAPIImportService {
	return &DefaultOpenAPIImportService{
		packageService: packageService,
		httpClient:     &http.Client{Timeout: openAPIFetchTimeout, CheckRedirect: sameHostRedirects},
	}
}

// sameHostRedirects follows a few redirects, and only on the host of the specUrl, so a URL
// that passed review cannot bounce the server to another (possibly internal) host.
func sameHostRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= maxOpenAPIRedirects {
		return fmt.Errorf("%w: stopped after %d redirects", ErrOpenAPIFetch, maxOpenAPIRedirects)
	}
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("%w: redirect to another host (%s) is not followed", ErrOpenAPIFetch, req.URL.Host)
	}
	return nil
}

// Import converts the document and, unless DryRun is set, saves the package.
func (s *DefaultOpenAPIImportService) Import(ctx context.Context, req OpenAPIImport) (*openapi.Result, error) {
	spec := req.Spec
	if len(spec) > MaxOpenAPIDocumentBytes {
		return nil, fmt.Errorf("%w: document is larger than %d bytes", openapi.ErrInvalidDocument, MaxOpenAPIDocumentBytes)
	}
	if len(spec) == 0 {
		fetched, err := s.fetch(ctx, req.SpecURL)
		if err != nil {
			return nil, err
		}
		spec = fetched
	}

	result, err := openapi.Convert(ctx, spec, openapi.Options{
		PackageID:  req.PackageID,
		BaseURL:    req.BaseURL,
		SourceURL:  req.SpecURL,
		Operations: req.Operations,
	})
	if err != nil {
		return result, err
	}
	if packages.IsReservedID(result.Package.ID) {
		return result, fmt.Errorf("%w: %s", packages.ErrReservedPackageID, result.Package.ID)
	}
	if req.DryRun {
		return result, nil
	}
	if _, err := s.packageService.Save(result.Package); err != nil {
		return result, err
	}
	return result, nil
}

func (s *DefaultOpenAPIImportService) fetch(ctx context.Context, specURL string) ([]byte, error) {
	u, err := url.Parse(specURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w: specUrl must be an absolute http(s) URL", ErrOpenAPIFetch)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOpenAPIFetch, err)
	}
	req.Header.Set("Accept", "application/json, application/yaml, text/yaml, */*;q=0.8")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOpenAPIFetch, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered HTTP %d", ErrOpenAPIFetch, u.Host, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxOpenAPIDocumentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOpenAPIFetch, err)
	}
	if len(body) > MaxOpenAPIDocumentBytes {
		return nil, fmt.Errorf("%w: document is larger than %d bytes", ErrOpenAPIFetch, MaxOpenAPIDocumentBytes)
	}
	return body, nil
}

package fuse

import (
	"context"
	"errors"
	"net/http"
)

// RegisterPackage creates or replaces a function package (PUT /v1/packages/{packageID}). When
// pkg.ID is empty it is set to packageID.
func (c *Client) RegisterPackage(ctx context.Context, packageID string, pkg Package) (*RegisterPackageResponse, error) {
	if packageID == "" {
		return nil, errors.New("fuse: packageID is required")
	}
	if pkg.ID == "" {
		pkg.ID = packageID
	}
	var out RegisterPackageResponse
	if err := c.do(ctx, http.MethodPut, pathEscape("v1", "packages", packageID), nil, pkg, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPackage returns one package (GET /v1/packages/{packageID}).
func (c *Client) GetPackage(ctx context.Context, packageID string) (*Package, error) {
	var out Package
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "packages", packageID), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListPackages lists every registered package (GET /v1/packages).
func (c *Client) ListPackages(ctx context.Context) (*PackageList, error) {
	var out PackageList
	if err := c.do(ctx, http.MethodGet, "/v1/packages", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeletePackage deletes a package (DELETE /v1/packages/{packageID}). While a workflow uses it, the error
// has the code CodePackageInUse.
func (c *Client) DeletePackage(ctx context.Context, packageID string) (*DeletePackageResponse, error) {
	var out DeletePackageResponse
	if err := c.do(ctx, http.MethodDelete, pathEscape("v1", "packages", packageID), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ImportOpenAPI turns an OpenAPI 3.x document into a package with one "rest" function per
// operation (POST /v1/packages/openapi). With DryRun the package is returned but not saved.
func (c *Client) ImportOpenAPI(ctx context.Context, req ImportOpenAPIRequest) (*ImportOpenAPIResponse, error) {
	if len(req.Spec) == 0 && req.SpecURL == "" {
		return nil, errors.New("fuse: spec or specUrl is required")
	}
	var out ImportOpenAPIResponse
	if err := c.do(ctx, http.MethodPost, "/v1/packages/openapi", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

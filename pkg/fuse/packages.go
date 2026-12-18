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

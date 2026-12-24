// Package brasilapi provides one workflow function per BrasilAPI endpoint
// (https://brasilapi.com.br/docs): CEP, CNPJ, banks, holidays, DDD, FIPE, IBGE,
// interest rates, exchange rates, NCM, PIX participants, registro.br and more.
package brasilapi

import (
	"net/http"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// PackageID is the id of the BrasilAPI package
	PackageID = "fuse/pkg/brasilapi"
	// DefaultBaseURL is the public BrasilAPI base URL
	DefaultBaseURL = "https://brasilapi.com.br/api"
)

// New creates the BrasilAPI package backed by the public API
func New() *workflow.Package {
	return NewWithClient(DefaultBaseURL, http.DefaultClient)
}

// NewWithClient creates the BrasilAPI package against baseURL (for a self-hosted
// BrasilAPI or a test server) using the given HTTP client.
func NewWithClient(baseURL string, httpClient *http.Client) *workflow.Package {
	c := &client{baseURL: baseURL, http: httpClient}
	functions := make([]*workflow.PackagedFunction, 0, len(Endpoints))
	for _, ep := range Endpoints {
		functions = append(functions, workflow.NewFunction(ep.ID, ep.Metadata(), c.function(ep)))
	}
	return workflow.NewPackage(PackageID, functions...).Repeatable()
}

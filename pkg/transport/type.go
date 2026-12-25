// Package transport communication between core<->package-providers
package transport

// Type defines the type of transport driver to use for core<->package-provider communication
type Type string

// default supported types
const (
	HTTP Type = "http"
	gRPC Type = "grpc"
	// REST calls a third-party HTTP API directly from the engine, as described by the
	// function's HTTPOperation (e.g. a package generated from an OpenAPI document).
	REST Type = "rest"
	// Pull leaves the step for a worker, which asks the engine for work and sends back the result.
	// The engine never calls the worker, so the package needs no endpoint (ADR-0097).
	Pull Type = "pull"
)

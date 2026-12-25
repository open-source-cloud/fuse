package packages

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/open-source-cloud/fuse/internal/actors/actor"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// NewLoadedPackage creates a new LoadedPackage
func NewLoadedPackage(id string, functions map[string]*LoadedFunction) *LoadedPackage {
	return &LoadedPackage{
		ID:        id,
		Functions: functions,
	}
}

// LoadedPackage defines the interface of a LoadedPackage
type LoadedPackage struct {
	ID        string                     `json:"id"`
	Functions map[string]*LoadedFunction `json:"functions"`
}

// GetFunctionMetadata gets function metadata from FunctionID
func (p *LoadedPackage) GetFunctionMetadata(functionID string) (*FunctionMetadata, error) {
	function, exists := p.Functions[functionID]
	if !exists {
		return nil, ErrLoadedFunctionNotFound
	}
	return function.Metadata, nil
}

// ExecuteFunction executes function based on FunctionID. A panic of the function becomes an error:
// it would end the worker before it reports a result, and the workflow would wait for it forever.
func (p *LoadedPackage) ExecuteFunction(handle actor.Handle, functionID string, execInfo *workflow.ExecutionInfo) (result workflow.FunctionResult, err error) {
	function, exists := p.Functions[functionID]
	if !exists {
		return workflow.FunctionResult{}, fmt.Errorf("function %s not found", functionID)
	}
	if function.Transport == nil {
		return workflow.FunctionResult{}, fmt.Errorf("function %s has no transport (package likely loaded from persistence without its code-backed function)", functionID)
	}

	defer func() {
		if r := recover(); r != nil {
			result, err = workflow.FunctionResult{}, transport.PanicError(execInfo, r)
		}
	}()
	return function.Transport.Execute(handle, execInfo)
}

// ExecuteFunctionSync executes a function synchronously, without a worker handle.
// It is used for in-process tool invocation (ai/agent) of synchronous functions,
// where the result is returned inline rather than via the actor system.
func (p *LoadedPackage) ExecuteFunctionSync(functionID string, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	function, exists := p.Functions[functionID]
	if !exists {
		return workflow.FunctionResult{}, fmt.Errorf("function %s not found", functionID)
	}
	if function.Transport == nil {
		return workflow.FunctionResult{}, fmt.Errorf("function %s has no transport (package likely loaded from persistence without its code-backed function)", functionID)
	}

	return function.Transport.ExecuteSync(execInfo)
}

// ExecuteFunctionAndWait runs a function outside the actor system and waits for its output. Only
// functions that are part of the engine can run this way.
func (p *LoadedPackage) ExecuteFunctionAndWait(ctx context.Context, functionID string, execInfo *workflow.ExecutionInfo) (workflow.FunctionOutput, error) {
	function, exists := p.Functions[functionID]
	if !exists {
		return workflow.FunctionOutput{}, fmt.Errorf("function %s not found", functionID)
	}
	internal, ok := function.Transport.(*transport.InternalFunctionTransport)
	if !ok {
		return workflow.FunctionOutput{}, fmt.Errorf("function %s is not part of the engine", functionID)
	}
	return internal.ExecuteAndWait(ctx, execInfo)
}

// isReadRequest reports whether an imported API function only reads.
func isReadRequest(op *workflow.HTTPOperation) bool {
	return op != nil && (strings.EqualFold(op.Method, http.MethodGet) || strings.EqualFold(op.Method, http.MethodHead))
}

// MapToRegistryPackage converts from pkg/packages.Package into internal/packages.LoadedPackage
func MapToRegistryPackage(pkg *workflow.Package) *LoadedPackage {
	return mapToRegistryPackage(pkg, nil, nil)
}

// mapToRegistryPackage gives rest functions the store their file uploads are read from, and pull
// functions the place where workers take their steps.
func mapToRegistryPackage(pkg *workflow.Package, store *files.Store, tasks transport.WorkerTasks) *LoadedPackage {
	functions := make(map[string]*LoadedFunction, len(pkg.Functions))
	for _, function := range pkg.Functions {
		functionID := fmt.Sprintf("%s/%s", pkg.ID, function.ID)

		m := function.Metadata
		metadata := &FunctionMetadata{
			Transport:  m.Transport,
			Repeatable: m.Repeatable || isReadRequest(m.HTTP),
			Resumable:  m.Resumable,
			Input: FunctionInputMetadata{
				CustomParameters: m.Input.CustomParameters,
				Parameters:       make(map[string]workflow.ParameterSchema, len(m.Input.Parameters)),
				Edges: FunctionInputEdgeMetadata{
					Count:      m.Input.Edges.Count,
					Parameters: make(map[string]workflow.ParameterSchema, len(m.Input.Edges.Parameters)),
				},
			},
			Output: FunctionOutputMetadata{
				Parameters:             make(map[string]workflow.ParameterSchema, len(m.Output.Parameters)),
				ConditionalOutput:      m.Output.ConditionalOutput,
				ConditionalOutputField: m.Output.ConditionalOutputField,
				Edges:                  make(map[string]FunctionOutputEdgeMetadata, len(m.Output.Edges)),
			},
		}

		// input maps
		for _, param := range m.Input.Parameters {
			metadata.Input.Parameters[param.Name] = param
		}
		for _, edge := range m.Input.Edges.Parameters {
			metadata.Input.Edges.Parameters[edge.Name] = edge
		}

		// output maps
		for _, param := range m.Output.Parameters {
			metadata.Output.Parameters[param.Name] = param
		}
		for _, edge := range m.Output.Edges {
			outputEdge := FunctionOutputEdgeMetadata{
				Name:            edge.Name,
				ConditionalEdge: edge.ConditionalEdge,
				Count:           edge.Count,
				Parameters:      make(map[string]workflow.ParameterSchema, len(edge.Parameters)),
			}
			for _, param := range edge.Parameters {
				outputEdge.Parameters[param.Name] = param
			}
			metadata.Output.Edges[edge.Name] = outputEdge
		}

		switch {
		case function.Metadata.Transport == transport.Internal && function.Function != nil:
			functions[functionID] = NewLoadedInternalFunction(
				functionID,
				metadata,
				function.Function,
			)
		case function.Metadata.Transport == pkgtransport.REST && function.Metadata.HTTP != nil:
			// The request is described by data, so the function stays executable after a
			// persistence reload or on another replica (ADR-0039).
			functions[functionID] = &LoadedFunction{
				ID:        functionID,
				Metadata:  metadata,
				Transport: transport.NewRESTFunctionTransport(function.Metadata.HTTP, store),
			}
		case function.Metadata.Transport == pkgtransport.HTTP && pkg.Endpoint != "":
			// A worker package (ADR-0037): the engine calls the worker at pkg.Endpoint. This also
			// works after a persistence reload, since the endpoint is part of the package data.
			functions[functionID] = &LoadedFunction{
				ID:        functionID,
				Metadata:  metadata,
				Transport: transport.NewHTTPFunctionTransport(pkg.Endpoint, pkg.ID, function.ID, store),
			}
		case function.Metadata.Transport == pkgtransport.Pull:
			functions[functionID] = &LoadedFunction{
				ID:        functionID,
				Metadata:  metadata,
				Transport: transport.NewPullFunctionTransport(pkg.ID, function.ID, tasks),
			}
		default:
			// Either a non-internal transport, or an internal package without its code-backed
			// function pointer (PackagedFunction.Function is json:"-", so it is lost whenever a
			// package arrives as JSON over the API or is decoded from persistence). Register it as
			// metadata-only (no executable transport); Registry.Register preserves any executable
			// entry already registered from code rather than downgrading it.
			functions[functionID] = NewLoadedFunction(
				functionID,
				metadata,
			)
		}
	}
	return NewLoadedPackage(pkg.ID, functions)
}

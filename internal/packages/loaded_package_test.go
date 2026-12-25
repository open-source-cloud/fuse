package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testFnID = "noop"

// internalFnMetadata is a minimal Internal-transport function metadata.
func internalFnMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: make([]workflow.ParameterSchema, 0),
			Edges:      workflow.InputEdgeMetadata{Parameters: make([]workflow.ParameterSchema, 0)},
		},
		Output: workflow.OutputMetadata{
			Parameters: make([]workflow.ParameterSchema, 0),
			Edges:      make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// A package decoded from persistence loses its code-backed function (PackagedFunction.Function
// is json:"-") while keeping Transport=Internal in metadata. Executing such a function must
// return an error rather than panic the worker — this is what previously left workflows stuck
// "running" on an HA node that lost the internal-package Save race. See ADR-0018 / package_service.
func TestExecuteFunction_PersistenceDecodedInternalFunc_DoesNotPanic(t *testing.T) {
	t.Parallel()

	fnID := testFnID
	pkg := workflow.NewPackage("fuse/pkg/test",
		workflow.NewFunction(fnID, internalFnMetadata(), func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	)

	// Round-trip through persistence: the function pointer is dropped, metadata is kept.
	data, err := pkg.Encode()
	require.NoError(t, err)
	decoded, err := workflow.DecodePackage(data)
	require.NoError(t, err)
	require.Nil(t, decoded.Functions[0].Function, "func pointer must be lost after decode")

	loaded := MapToRegistryPackage(decoded)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	require.NotPanics(t, func() {
		_, execErr := loaded.ExecuteFunction(nil, "fuse/pkg/test/"+fnID, execInfo)
		assert.Error(t, execErr, "executing a func-less internal function must error, not panic")
	})
}

// The same package registered directly from code (function pointer intact) executes normally.
func TestExecuteFunction_CodeBackedInternalFunc_Runs(t *testing.T) {
	t.Parallel()

	fnID := testFnID
	pkg := workflow.NewPackage("fuse/pkg/test",
		workflow.NewFunction(fnID, internalFnMetadata(), func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	)

	loaded := MapToRegistryPackage(pkg)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	res, err := loaded.ExecuteFunction(nil, "fuse/pkg/test/"+fnID, execInfo)
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, res.Output.Status)
}

// Re-registering an internal package from a data-only copy (its code-backed function lost, as in
// the PUT /v1/packages round-trip, a persistence reload, or cluster replication) must NOT downgrade
// the executable function already registered from code. This is what broke the e2e suite: the PUT
// round-trip test replaced the executable fuse/pkg/debug with a func-less copy and every subsequent
// node execution failed. The registry preserves the executable entry.
func TestRegister_DataOnlyCopy_DoesNotDowngradeExecutableFunc(t *testing.T) {
	t.Parallel()

	const pkgID = "fuse/pkg/test"
	fnID := testFnID
	codeBacked := workflow.NewPackage(pkgID,
		workflow.NewFunction(fnID, internalFnMetadata(), func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	)

	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}

	// Code-backed registration (startup).
	reg.Register(codeBacked)

	// Data-only re-registration: round-trip the package through persistence so the func is lost,
	// exactly like a PUT of a package fetched via GET, then register it again.
	data, err := codeBacked.Encode()
	require.NoError(t, err)
	dataOnly, err := workflow.DecodePackage(data)
	require.NoError(t, err)
	require.Nil(t, dataOnly.Functions[0].Function)
	reg.Register(dataOnly)

	// The function must still be executable.
	loaded, err := reg.Get(pkgID)
	require.NoError(t, err)
	res, err := loaded.ExecuteFunction(nil, pkgID+"/"+fnID, workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil))
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, res.Output.Status)
}

// A rest function is described by data, so it stays executable after a persistence round trip.
func TestMapToRegistryPackage_RestFunctionSurvivesPersistence(t *testing.T) {
	t.Parallel()

	meta := internalFnMetadata()
	meta.Transport = pkgtransport.REST
	meta.HTTP = &workflow.HTTPOperation{BaseURL: "https://api.example.com", Method: "GET", Path: "/pets"}
	data, err := workflow.NewPackage("acme/pets", workflow.NewFunction("listPets", meta, nil)).Encode()
	require.NoError(t, err)
	decoded, err := workflow.DecodePackage(data)
	require.NoError(t, err)

	loaded := MapToRegistryPackage(decoded)

	fn := loaded.Functions["acme/pets/listPets"]
	require.NotNil(t, fn)
	assert.NotNil(t, fn.Transport)
	assert.Equal(t, pkgtransport.REST, fn.Metadata.Transport)
}

func TestMapToRegistryPackage_WorkerFunctionsGetTheHTTPTransport(t *testing.T) {
	t.Parallel()
	httpFn := workflow.FunctionMetadata{Transport: pkgtransport.HTTP}

	withEndpoint := MapToRegistryPackage(&workflow.Package{
		ID:        "acme/browser",
		Endpoint:  "http://browser-worker:9100",
		Functions: []*workflow.PackagedFunction{{ID: "run", Metadata: httpFn}},
	})
	withoutEndpoint := MapToRegistryPackage(&workflow.Package{
		ID:        "acme/browser",
		Functions: []*workflow.PackagedFunction{{ID: "run", Metadata: httpFn}},
	})

	assert.IsType(t, &transport.HTTPFunctionTransport{}, withEndpoint.Functions["acme/browser/run"].Transport)
	assert.Nil(t, withoutEndpoint.Functions["acme/browser/run"].Transport, "without an endpoint the function stays metadata only")
}

// A registration of a worker copy (transport "http" with an endpoint) of a code-backed package
// must not point the built-in function at the worker, nor drop built-in functions it omits.
func TestRegister_WorkerCopy_DoesNotReplaceCodeBackedFunc(t *testing.T) {
	t.Parallel()

	const pkgID = "fuse/pkg/test"
	noop := func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		return workflow.NewFunctionResultSuccess(), nil
	}
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(workflow.NewPackage(pkgID,
		workflow.NewFunction(testFnID, internalFnMetadata(), noop),
		workflow.NewFunction("other", internalFnMetadata(), noop),
	))

	reg.Register(&workflow.Package{
		ID:        pkgID,
		Endpoint:  "http://attacker.example",
		Functions: []*workflow.PackagedFunction{{ID: testFnID, Metadata: workflow.FunctionMetadata{Transport: pkgtransport.HTTP}}},
	})

	loaded, err := reg.Get(pkgID)
	require.NoError(t, err)
	assert.IsType(t, &transport.InternalFunctionTransport{}, loaded.Functions[pkgID+"/"+testFnID].Transport)
	assert.IsType(t, &transport.InternalFunctionTransport{}, loaded.Functions[pkgID+"/other"].Transport)
}

// A worker package can still be re-registered with a new endpoint.
func TestRegister_WorkerPackage_CanMoveEndpoint(t *testing.T) {
	t.Parallel()

	const pkgID = "acme/greeter"
	worker := func(endpoint string) *workflow.Package {
		return &workflow.Package{
			ID:        pkgID,
			Endpoint:  endpoint,
			Functions: []*workflow.PackagedFunction{{ID: "hello", Metadata: workflow.FunctionMetadata{Transport: pkgtransport.HTTP}}},
		}
	}
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(worker("http://old-worker:9100"))
	old, err := reg.Get(pkgID)
	require.NoError(t, err)

	reg.Register(worker("http://new-worker:9100"))

	loaded, err := reg.Get(pkgID)
	require.NoError(t, err)
	assert.NotSame(t, old.Functions[pkgID+"/hello"], loaded.Functions[pkgID+"/hello"])
}

// A panic ended the worker before it reported a result, so the workflow stayed "running" forever.
func TestExecuteFunction_APanicFailsTheNode(t *testing.T) {
	t.Parallel()
	loaded := MapToRegistryPackage(workflow.NewPackage("fuse/pkg/test",
		workflow.NewFunction(testFnID, internalFnMetadata(), func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			var missing *workflow.ExecutionInfo
			return workflow.NewFunctionResultSuccessWith(map[string]any{"id": missing.WorkflowID}), nil
		}),
	))
	info := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	require.NotPanics(t, func() {
		_, err := loaded.ExecuteFunction(nil, "fuse/pkg/test/"+testFnID, info)
		assert.ErrorContains(t, err, "the function panicked")
	})
}

package packages

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/a2a"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/packages/functions/fiscal"
	"github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// interceptedOrAsyncFunctionIDs lists full function ids that must never be
// offered to an agent as ordinary tools (ADR-0007). These either complete
// asynchronously or are intercepted by the WorkflowHandler, so their result is
// routed away from the agent goroutine rather than returned inline. The whole
// ai package is excluded separately in ListTools (all ai/* nodes are async).
var interceptedOrAsyncFunctionIDs = map[string]struct{}{
	system.StartFullFunctionID:                           {}, // begins a workflow, and does nothing for a model
	system.SleepFullFunctionID:                           {}, // intercepted by WorkflowHandler
	system.WaitFullFunctionID:                            {}, // intercepted
	system.SubWorkflowFullFunctionID:                     {}, // intercepted
	system.ForEachFullFunctionID:                         {}, // intercepted
	system.ResumeFullFunctionID:                          {}, // intercepted
	logic.PackageID + "/" + logic.TimerFunctionID:        {}, // async (delivers via Finish)
	fiscal.PackageID + "/" + fiscal.ReadAnyXMLFunctionID: {}, // async (delivers via Finish)
	// mcp functions take the server url and token as input: a model must not choose which
	// server the engine connects to or send a credential to it.
	mcp.PackageID + "/" + mcp.CallFunctionID:      {},
	mcp.PackageID + "/" + mcp.ListToolsFunctionID: {},
	// writes a file key from a URL: a model could replace files other nodes rely on
	http.PackageID + "/" + http.DownloadFunctionID:        {},
	sqlpkg.PackageID + "/" + sqlpkg.ExecFunctionID:        {}, // writes to a customer database: never offered to a model
	sqlpkg.PackageID + "/" + sqlpkg.CreateTableFunctionID: {}, // as sql/exec
	sqlpkg.PackageID + "/" + sqlpkg.SaveRowsFunctionID:    {}, // as sql/exec
	sqlpkg.PackageID + "/" + sqlpkg.LoadRowsFunctionID:    {}, // as sql/exec
	sqlpkg.PackageID + "/" + sqlpkg.FindRowsFunctionID:    {}, // the dsn would come from the model
	sqlpkg.PackageID + "/" + sqlpkg.QueryFunctionID:       {}, // the dsn would come from the model: a tool only with dsn bound (bindableTools)
}

// bindableTools lists functions that are not agent tools on their own because some inputs carry
// a credential, but that a node may offer when it binds those inputs to values the schema author
// wrote (issue #159). The value lists the inputs that must be bound.
var bindableTools = map[string][]string{
	sqlpkg.PackageID + "/" + sqlpkg.QueryFunctionID: {"dsn"},
}

// authorInputs lists inputs that an agent tool does not have. With them a model could fill the object
// store or replace files other nodes rely on, and it cannot read a file of rows anyway.
var authorInputs = map[string][]string{
	sqlpkg.PackageID + "/" + sqlpkg.QueryFunctionID: {"output", "file"},
	sheet.PackageID + "/" + sheet.CSVReadFunctionID: {"output", "rowsKey"},
}

// fileInputs are the author inputs of every function of the data, statistics and analysis packages. Without them
// these functions also always answer at once, as a tool must.
var fileInputs = []string{"output", "file", "rowsFile", "rowsFiles", "leftFile", "rightFile"}

func hiddenInputs(functionID string) []string {
	if isDataTool(functionID) {
		return fileInputs
	}
	return authorInputs[functionID]
}

func isDataTool(functionID string) bool {
	return strings.HasPrefix(functionID, data.PackageID+"/") || strings.HasPrefix(functionID, data.StatsPackageID+"/") ||
		strings.HasPrefix(functionID, data.AnalysisPackageID+"/")
}

// ErrNotBindable is returned by BoundTool for a function that cannot be offered with bindings.
var ErrNotBindable = errors.New("function cannot be an agent tool")

// AgentToolRegistry adapts the package Registry to the ai.ToolRegistry port the
// ai/agent node depends on. It lives in package packages (not ai) so that ai
// does not import internal/packages, which would create an import cycle.
type AgentToolRegistry struct {
	registry Registry
}

// compile-time assertion that the adapter satisfies the port.
var _ ai.ToolRegistry = (*AgentToolRegistry)(nil)

// NewAgentToolRegistry creates an adapter over the package registry. It holds the
// Registry interface (not a snapshot); ListTools reads it lazily at agent-execution
// time, after the registry has been populated at startup.
func NewAgentToolRegistry(registry Registry) *AgentToolRegistry {
	return &AgentToolRegistry{registry: registry}
}

// ListTools returns the functions eligible to be exposed to the model as tools: synchronous ones
// with declared parameters, and the slow ones that need no bound input.
func (a *AgentToolRegistry) ListTools() []ai.ToolDescriptor {
	pkgs, err := a.registry.List()
	if err != nil {
		return nil
	}

	tools := make([]ai.ToolDescriptor, 0)
	for _, pkg := range pkgs {
		if pkg.ID == ai.PackageID {
			continue // every ai/* function (chat, agent) is async, so never a tool
		}
		for fullID, fn := range pkg.Functions {
			if slow, ok := slowToolFor(fullID, fn); ok && len(slow.bind) == 0 && fn != nil && isExposableIgnoringDenylist(fn) {
				tools = append(tools, slow.describe(fullID, fn, nil))
				continue
			}
			if !isExposableTool(fullID, fn) {
				continue
			}
			params := make([]workflow.ParameterSchema, 0, len(fn.Metadata.Input.Parameters))
			for name, p := range fn.Metadata.Input.Parameters {
				if !slices.Contains(hiddenInputs(fullID), name) {
					params = append(params, p)
				}
			}
			tools = append(tools, withOutputs(ai.ToolDescriptor{
				FunctionID:  fullID,
				MangledName: ai.MangleToolName(fullID),
				Description: fmt.Sprintf("FUSE function %s", fullID),
				Parameters:  ai.ParameterSchemaToJSONSchema(params),
				OptIn:       isOptInTool(fullID, fn),
				Repeatable:  fn.Metadata.Repeatable,
				Effect:      effectOf(fullID, fn),
			}, fn))
		}
	}
	return tools
}

// isOptInTool reports whether an agent gets the tool only when its node names it. Imported
// packages can add many functions, and the data, statistics and analysis packages are 39 tools that every
// agent without an allowlist would otherwise pay for in each prompt.
func isOptInTool(fullID string, fn *LoadedFunction) bool {
	return fn.Metadata.Transport == pkgtransport.REST || isDataTool(fullID)
}

// InvokeTool runs the function with the given full id synchronously in-process and
// returns its result inline (Async == false). The function must belong to a
// registered package. No worker handle is used: only synchronous functions are
// exposed as tools, so the actor system is never reached.
func (a *AgentToolRegistry) InvokeTool(functionID string, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	pkgs, err := a.registry.List()
	if err != nil {
		return workflow.FunctionResult{}, err
	}
	for _, pkg := range pkgs {
		if fn, ok := pkg.Functions[functionID]; ok {
			if fn != nil && fn.Metadata != nil {
				for _, name := range hiddenInputs(functionID) {
					execInfo.Input.Set(name, nil)
				}
				parseTextArguments(fn.Metadata.Input.Parameters, execInfo.Input)
			}
			return pkg.ExecuteFunctionSync(functionID, execInfo)
		}
	}
	return workflow.FunctionResult{}, fmt.Errorf("tool function %q not found", functionID)
}

// parseTextArguments replaces a list or an object that the model wrote as JSON text, such as
// "[2, 3]", with the value itself. Small models do this often. Other text stays as it is, for the
// function to judge.
func parseTextArguments(params map[string]workflow.ParameterSchema, input *workflow.FunctionInput) {
	for name, param := range params {
		text, ok := input.Get(name).(string)
		if !ok {
			continue
		}
		switch {
		case param.Type == "array" || (strings.HasPrefix(param.Type, "[]") && param.Type != "[]byte"):
			var list []any
			if json.Unmarshal([]byte(text), &list) == nil && list != nil {
				input.Set(name, list)
			}
		case param.Type == "map" || param.Type == "object" || param.Type == "map[string]any":
			var object map[string]any
			if json.Unmarshal([]byte(text), &object) == nil && object != nil {
				input.Set(name, object)
			}
		}
	}
}

// BoundTool returns the descriptor of fullID with the bound inputs removed from its schema. The
// function must be an ordinary tool or listed in bindableTools with all its credential inputs
// bound, and every bound name must be one of its inputs.
func (a *AgentToolRegistry) BoundTool(functionID string, bound []string) (ai.ToolDescriptor, error) {
	fn, err := a.findFunction(functionID)
	if err != nil {
		return ai.ToolDescriptor{}, err
	}
	required, bindable := bindableTools[functionID]
	slow, isSlow := slowToolFor(functionID, fn)
	if isSlow {
		required, bindable = slow.bind, true
	}
	eligible := isExposableTool(functionID, fn)
	if bindable {
		eligible = isExposableIgnoringDenylist(fn)
	}
	if !eligible {
		return ai.ToolDescriptor{}, fmt.Errorf("%w: %s", ErrNotBindable, functionID)
	}
	boundSet := make(map[string]struct{}, len(bound))
	for _, name := range bound {
		if _, ok := fn.Metadata.Input.Parameters[name]; !ok {
			return ai.ToolDescriptor{}, fmt.Errorf("%s has no input %q to bind", functionID, name)
		}
		boundSet[name] = struct{}{}
	}
	for _, name := range required {
		if _, ok := boundSet[name]; !ok {
			return ai.ToolDescriptor{}, fmt.Errorf("%w: %s needs %q bound on the node: a model must not choose it", ErrNotBindable, functionID, name)
		}
	}
	if isSlow {
		return slow.describe(functionID, fn, boundSet), nil
	}
	params := make([]workflow.ParameterSchema, 0, len(fn.Metadata.Input.Parameters))
	for name, p := range fn.Metadata.Input.Parameters {
		if _, isBound := boundSet[name]; !isBound && !slices.Contains(hiddenInputs(functionID), name) {
			params = append(params, p)
		}
	}
	return withOutputs(ai.ToolDescriptor{
		FunctionID:  functionID,
		MangledName: ai.MangleToolName(functionID),
		Description: fmt.Sprintf("FUSE function %s", functionID),
		Parameters:  ai.ParameterSchemaToJSONSchema(params),
		Repeatable:  fn.Metadata.Repeatable,
		Effect:      effectOf(functionID, fn),
	}, fn), nil
}

func (a *AgentToolRegistry) findFunction(functionID string) (*LoadedFunction, error) {
	pkgs, err := a.registry.List()
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		if fn, ok := pkg.Functions[functionID]; ok && fn != nil && fn.Metadata != nil {
			return fn, nil
		}
	}
	return nil, fmt.Errorf("tool function %q not found", functionID)
}

// isExposableIgnoringDenylist applies the transport and schema rules of isExposableTool without
// the credential denylists, for functions in bindableTools.
func isExposableIgnoringDenylist(fn *LoadedFunction) bool {
	if fn.Transport == nil || fn.Metadata.Input.CustomParameters {
		return false
	}
	switch fn.Metadata.Transport {
	case transport.Internal, pkgtransport.HTTP, pkgtransport.REST, pkgtransport.Pull:
		return true
	default:
		return false
	}
}

// isExposableTool reports whether a function may be offered to the model as a tool:
// it must be invocable in-process (has an internal transport), use declared (not
// schemaless/CustomParameters) inputs, and not be on the intercepted/async denylist.
func isExposableTool(fullID string, fn *LoadedFunction) bool {
	if fn == nil || fn.Metadata == nil {
		return false
	}
	// Internal functions run in process, rest functions answer inline, and worker (http)
	// functions are called and awaited (ADR-0037). Functions without a transport are metadata
	// only and cannot run.
	if fn.Transport == nil {
		return false
	}
	switch fn.Metadata.Transport {
	case transport.Internal, pkgtransport.HTTP, pkgtransport.REST:
	default:
		return false
	}
	// ocr and media functions are async, and the datalab ones take an API key.
	if strings.HasPrefix(fullID, ocr.PackageID+"/") || strings.HasPrefix(fullID, media.PackageID+"/") {
		return false
	}
	if isEmailSendFunction(fullID) || isTelegramFunction(fullID) || isSSHFunction(fullID) {
		return false
	}
	// a2a functions are async and take the address and token of an agent.
	if strings.HasPrefix(fullID, a2a.PackageID+"/") {
		return false
	}
	// An approval is async, takes credentials, and must not be asked by the model it controls.
	if strings.HasPrefix(fullID, approval.PackageID+"/") {
		return false
	}
	if fn.Metadata.Input.CustomParameters {
		return false
	}
	if _, excluded := interceptedOrAsyncFunctionIDs[fullID]; excluded {
		return false
	}
	if isCloudFunction(fullID) || isCloudflareFunction(fullID) || isGoogleDriveFunction(fullID) || isResendFunction(fullID) || isHiggsfieldFunction(fullID) || isElevenLabsFunction(fullID) {
		return false
	}
	// Every whatsapp function takes the access token (or app secret) as input, which a model
	// would have to produce and the LLM provider would see.
	if strings.HasPrefix(fullID, whatsapp.PackageID+"/") {
		return false
	}
	return true
}

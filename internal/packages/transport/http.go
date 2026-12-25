package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/open-source-cloud/fuse/internal/actors/actor"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// ExecutePath is the path the engine calls on a package worker (ADR-0037).
const ExecutePath = "/execute"

// maxWorkerResponseBytes bounds how much of a worker response the engine reads.
const maxWorkerResponseBytes = 16 << 20

// maxWorkerErrorBytes bounds how much of a failed worker response goes into the node output.
const maxWorkerErrorBytes = 4 << 10

// ErrEndpointNotAllowed is returned for a worker endpoint that is malformed or whose host is not
// in PACKAGE_WORKERS_ALLOWED_HOSTS.
var ErrEndpointNotAllowed = errors.New("transport: worker endpoint not allowed")

// workerClient does not follow redirects, so a worker cannot bounce the input and the bearer
// token to a host outside the allowlist.
var workerClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var errAsyncNotSupportedSync = errors.New("transport: worker accepted the call for later completion, which a synchronous call cannot wait for")

// HTTPOptions configures calls to package workers.
type HTTPOptions struct {
	// Timeout bounds one call to a worker, including the time the worker takes to answer.
	Timeout time.Duration
	// Token, when set, is sent as "Authorization: Bearer <token>" so workers can reject
	// calls that do not come from the engine.
	Token string
	// AllowedHosts, when not empty, lists the only hosts ("host" or "host:port") a worker endpoint
	// may use. Registration and execution reject any other endpoint.
	AllowedHosts []string
}

// ErrTokenWithoutAllowedHosts is returned by Validate when a worker token is set but any host may
// receive it.
var ErrTokenWithoutAllowedHosts = errors.New("transport: PACKAGE_WORKERS_TOKEN is set but PACKAGE_WORKERS_ALLOWED_HOSTS is empty; set the allowed worker hosts so the token is not sent to any endpoint an API caller registers")

// Validate rejects a worker token without an allowlist: anyone who can register a package could
// otherwise point an endpoint at their own host and receive the token.
func (o HTTPOptions) Validate() error {
	if o.Token != "" && len(o.AllowedHosts) == 0 {
		return ErrTokenWithoutAllowedHosts
	}
	return nil
}

var httpOptions atomic.Pointer[HTTPOptions]

// ConfigureHTTP sets the options used by every HTTP function transport. Call it once at startup.
func ConfigureHTTP(opts HTTPOptions) {
	httpOptions.Store(&opts)
}

// CheckEndpoint reports whether endpoint is an http(s) URL whose host is allowed.
func CheckEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: %q is not an http(s) URL", ErrEndpointNotAllowed, endpoint)
	}
	allowed := currentHTTPOptions().AllowedHosts
	if len(allowed) == 0 {
		return nil
	}
	host := strings.ToLower(u.Host)
	hostname := strings.ToLower(u.Hostname())
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" && (a == host || a == hostname) {
			return nil
		}
	}
	return fmt.Errorf("%w: host %q is not in PACKAGE_WORKERS_ALLOWED_HOSTS", ErrEndpointNotAllowed, u.Host)
}

func currentHTTPOptions() HTTPOptions {
	if o := httpOptions.Load(); o != nil {
		return *o
	}
	return HTTPOptions{Timeout: 5 * time.Minute}
}

// ExecuteRequest is the body the engine sends to POST {endpoint}/execute.
type ExecuteRequest struct {
	PackageID  string `json:"packageId"`
	FunctionID string `json:"functionId"`
	WorkflowID string `json:"workflowId"`
	ExecID     string `json:"execId"`
	// StepKey is the same each time the step runs again, so a worker can tell that it did the work before.
	StepKey     string         `json:"stepKey"`
	Environment string         `json:"environment,omitempty"`
	Input       map[string]any `json:"input"`
	// AcceptsFiles tells the worker that the engine saves the files of its answer.
	AcceptsFiles bool `json:"acceptsFiles,omitempty"`
}

// ExecuteResponse is the body of a 200 answer: the function output, and files for the engine to
// save, because a worker has no access to the object store.
type ExecuteResponse struct {
	workflow.FunctionOutput
	Files []OutputFile `json:"files,omitempty"`
}

// OutputFile is a file a worker returns next to its output.
type OutputFile struct {
	// File is the file key, as the function input of the workflow gave it.
	File    string `json:"file"`
	Content []byte `json:"contentBase64"`
}

// HTTPFunctionTransport runs a function on a package worker over HTTP. The worker answers
// 200 with a FunctionOutput when it finished, or 202 when it will post the result later to
// POST /v1/workflows/{workflowId}/execs/{execId}.
type HTTPFunctionTransport struct {
	endpoint   string
	packageID  string
	functionID string
	files      *files.Store
}

// NewHTTPFunctionTransport creates the transport for one function of a worker package. store keeps
// the files workers return; nil refuses them.
func NewHTTPFunctionTransport(endpoint, packageID, functionID string, store *files.Store) FunctionTransport {
	return &HTTPFunctionTransport{
		endpoint:   strings.TrimRight(endpoint, "/"),
		packageID:  packageID,
		functionID: functionID,
		files:      store,
	}
}

// Execute calls the worker off the function pool and reports through Finish.
func (t *HTTPFunctionTransport) Execute(handle actor.Handle, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	execInfo.Finish = func(out workflow.FunctionOutput) {
		if err := sendAsyncFunctionResult(handle.Node(), execInfo.WorkflowID, execInfo.ExecID, out); err != nil {
			log.Error().Err(err).Str("workflowID", string(execInfo.WorkflowID)).Str("execID", execInfo.ExecID.String()).
				Msg("failed to send worker function result")
		}
	}
	Go(execInfo, func() {
		out, accepted, err := t.call(execInfo, t.files)
		switch {
		case err != nil:
			execInfo.Finish(errorOutput(err))
		case accepted:
			// The worker completes through the async function result endpoint.
		default:
			execInfo.Finish(out)
		}
	})
	return workflow.NewFunctionResultAsync(), nil
}

// ExecuteSync calls the worker and waits for its answer, for agent tool calls. It saves no
// files: a model must not choose a file key, or it could replace a file other nodes rely on.
func (t *HTTPFunctionTransport) ExecuteSync(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	out, accepted, err := t.call(execInfo, nil)
	if err != nil {
		return workflow.FunctionResult{}, err
	}
	if accepted {
		return workflow.FunctionResult{}, errAsyncNotSupportedSync
	}
	return workflow.FunctionResult{Output: out}, nil
}

// call posts the request. It returns accepted=true on 202.
func (t *HTTPFunctionTransport) call(execInfo *workflow.ExecutionInfo, store *files.Store) (workflow.FunctionOutput, bool, error) {
	if err := CheckEndpoint(t.endpoint); err != nil {
		return workflow.FunctionOutput{}, false, err
	}
	opts := currentHTTPOptions()
	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()

	body, err := json.Marshal(ExecuteRequest{
		PackageID:   t.packageID,
		FunctionID:  t.functionID,
		WorkflowID:  string(execInfo.WorkflowID),
		ExecID:      execInfo.ExecID.String(),
		StepKey:     execInfo.StepKey,
		Environment: execInfo.Environment,
		Input:       revealInput(execInfo.Input),

		AcceptsFiles: store != nil,
	})
	if err != nil {
		return workflow.FunctionOutput{}, false, fmt.Errorf("transport: encode worker request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint+ExecutePath, bytes.NewReader(body))
	if err != nil {
		return workflow.FunctionOutput{}, false, fmt.Errorf("transport: build worker request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if opts.Token != "" {
		req.Header.Set("Authorization", "Bearer "+opts.Token)
	}

	resp, err := workerClient.Do(req)
	if err != nil {
		return workflow.FunctionOutput{}, false, fmt.Errorf("transport: call worker %s: %w", t.endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes))
	if err != nil {
		return workflow.FunctionOutput{}, false, fmt.Errorf("transport: read worker response: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusAccepted:
		return workflow.FunctionOutput{}, true, nil
	case http.StatusOK:
		var out ExecuteResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return workflow.FunctionOutput{}, false, fmt.Errorf("transport: worker response is not a function output: %w", err)
		}
		if out.Status == "" {
			out.Status = workflow.FunctionSuccess
		}
		if err := saveFiles(ctx, store, out.Files); err != nil {
			return workflow.FunctionOutput{}, false, err
		}
		return out.FunctionOutput, false, nil
	default:
		return workflow.FunctionOutput{}, false, fmt.Errorf("transport: worker answered HTTP %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(raw)), maxWorkerErrorBytes))
	}
}

func saveFiles(ctx context.Context, store *files.Store, outputs []OutputFile) error {
	if len(outputs) > 0 && store == nil {
		return errors.New("transport: the worker returned files, which this call cannot save")
	}
	for _, f := range outputs {
		if _, err := store.Put(ctx, f.File, f.Content); err != nil {
			return fmt.Errorf("transport: save file %q of the worker: %w", f.File, err)
		}
	}
	return nil
}

// revealInput turns secret values into plaintext for the worker. Workers run the function,
// so they need the same values an internal function reads through GetStr.
func revealInput(input *workflow.FunctionInput) map[string]any {
	if input == nil {
		return map[string]any{}
	}
	raw := input.Raw()
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if sv, ok := v.(secrets.SecretValue); ok {
			out[k] = sv.Reveal()
			continue
		}
		out[k] = v
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "... (truncated)"
}

func errorOutput(err error) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()})
}

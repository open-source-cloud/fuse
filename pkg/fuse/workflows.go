package fuse

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultPollInterval is the wait between status checks in WaitForWorkflow when none is given.
const DefaultPollInterval = time.Second

// TriggerWorkflow starts a new workflow from a schema (POST /v1/workflows/trigger).
func (c *Client) TriggerWorkflow(ctx context.Context, req TriggerWorkflowRequest) (*TriggerWorkflowResponse, error) {
	if req.SchemaID == "" {
		return nil, errors.New("fuse: schemaID is required")
	}
	var out TriggerWorkflowResponse
	if err := c.do(ctx, http.MethodPost, "/v1/workflows/trigger", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TriggerWebhook posts payload to a webhook trigger (POST /v1/hooks/{path}), the way an
// external sender would. path is the webhook path from the schema, with or without the
// leading slash. Schemas with a webhook secret also need the X-Hub-Signature-256 header,
// which this method does not compute.
func (c *Client) TriggerWebhook(ctx context.Context, path string, payload any) (*TriggerWorkflowResponse, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil, errors.New("fuse: webhook path is required")
	}
	segments := append([]string{"v1", "hooks"}, strings.Split(path, "/")...)
	var out TriggerWorkflowResponse
	if err := c.do(ctx, http.MethodPost, pathEscape(segments...), nil, payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkflow returns the current state of a workflow (GET /v1/workflows/{workflowID}).
func (c *Client) GetWorkflow(ctx context.Context, workflowID string) (*WorkflowStatus, error) {
	var out WorkflowStatus
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkflowResult returns the result of a workflow (GET /v1/workflows/{workflowID}/result). With a
// positive wait the engine holds the reply until the workflow ends, up to its own limit. While
// there is no result, the Status says how the workflow is and ResultURL is set.
func (c *Client) GetWorkflowResult(ctx context.Context, workflowID string, wait time.Duration) (*WorkflowResult, error) {
	query := url.Values{}
	if wait > 0 {
		query.Set("wait", wait.String())
	}
	var out WorkflowResult
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "result"), query, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// notFoundGrace is how long WaitForWorkflow keeps polling while the engine answers 404 for a
// workflow it has never seen. A trigger returns before the engine stores the workflow, so a
// short run of 404s is normal; a longer one means a wrong id.
var notFoundGrace = 30 * time.Second

// WaitForWorkflow polls GetWorkflow until the workflow reaches a terminal state (finished,
// error or cancelled) or ctx ends. It does not stop on its own while the workflow runs, so
// bound ctx with a deadline. A 404 before the first status is read as "not stored yet" and
// polling goes on for up to 30 seconds, then the 404 is returned; a 404 after a status was
// read is returned at once. It returns the last status it read; when ctx ends first the error
// wraps ctx.Err() and, if the last poll failed, that failure too. A non-positive interval uses
// DefaultPollInterval.
func (c *Client) WaitForWorkflow(ctx context.Context, workflowID string, interval time.Duration) (*WorkflowStatus, error) {
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	notFoundUntil := time.Now().Add(notFoundGrace)
	var last *WorkflowStatus
	var lastErr error
	for {
		status, err := c.GetWorkflow(ctx, workflowID)
		switch {
		case err == nil:
			last, lastErr = status, nil
			if IsTerminalState(status.Status) {
				return status, nil
			}
		case IsNotFound(err) && last == nil && time.Now().Before(notFoundUntil):
			lastErr = err
		case ctx.Err() != nil:
			// The poll was cut short by ctx; keep the earlier failure, if any, to report.
		default:
			return last, err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return last, errors.Join(ctx.Err(), lastErr)
			}
			return last, ctx.Err()
		case <-ticker.C:
		}
	}
}

// CancelWorkflow stops a running workflow (POST /v1/workflows/{workflowID}/cancel). Finished nodes that
// have an Undo are undone first.
func (c *Client) CancelWorkflow(ctx context.Context, workflowID, reason string) (*CancelWorkflowResponse, error) {
	return c.cancelWorkflow(ctx, workflowID, cancelRequest{Reason: reason})
}

// CancelWorkflowWithoutUndo stops a running workflow and leaves what its nodes did as it is. It also
// stops a workflow that is undoing its nodes.
func (c *Client) CancelWorkflowWithoutUndo(ctx context.Context, workflowID, reason string) (*CancelWorkflowResponse, error) {
	return c.cancelWorkflow(ctx, workflowID, cancelRequest{Reason: reason, SkipUndo: true})
}

type cancelRequest struct {
	Reason   string `json:"reason"`
	SkipUndo bool   `json:"skipUndo,omitempty"`
}

func (c *Client) cancelWorkflow(ctx context.Context, workflowID string, body cancelRequest) (*CancelWorkflowResponse, error) {
	var out CancelWorkflowResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "workflows", workflowID, "cancel"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RetryWorkflow retries a failed workflow (POST /v1/workflows/{workflowID}/retry).
func (c *Client) RetryWorkflow(ctx context.Context, workflowID string, req RetryWorkflowRequest) (*RetryWorkflowResponse, error) {
	var out RetryWorkflowResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "workflows", workflowID, "retry"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RetryNode retries one failed node execution (POST /v1/workflows/{workflowID}/retry-node).
func (c *Client) RetryNode(ctx context.Context, workflowID, execID string) (*RetryNodeResponse, error) {
	var out RetryNodeResponse
	body := struct {
		ExecID string `json:"execId"`
	}{ExecID: execID}
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "workflows", workflowID, "retry-node"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SendAsyncResult delivers the result of an async function execution
// (POST /v1/workflows/{workflowID}/execs/{execID}).
func (c *Client) SendAsyncResult(ctx context.Context, workflowID, execID string, result FunctionOutput) (*AsyncResultResponse, error) {
	var out AsyncResultResponse
	body := struct {
		Result FunctionOutput `json:"result"`
	}{Result: result}
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "workflows", workflowID, "execs", execID), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListAwakeables returns what a workflow is waiting on, oldest first
// (GET /v1/workflows/{workflowID}/awakeables).
func (c *Client) ListAwakeables(ctx context.Context, workflowID string) (*AwakeableList, error) {
	var out AwakeableList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "awakeables"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveAwakeable resumes a workflow waiting on an awakeable
// (POST /v1/awakeables/{awakeableID}/resolve).
func (c *Client) ResolveAwakeable(ctx context.Context, awakeableID string, data map[string]any) (*ResolveAwakeableResponse, error) {
	var out ResolveAwakeableResponse
	body := struct {
		Data map[string]any `json:"data"`
	}{Data: data}
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "awakeables", awakeableID, "resolve"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveByKey resumes the workflow that waits for a key (POST /v1/awakeables/resolve). It fails with a
// 404 when no workflow waits for it.
func (c *Client) ResolveByKey(ctx context.Context, req ResolveByKeyRequest) (*ResolveByKeyResponse, error) {
	var out ResolveByKeyResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "awakeables", "resolve"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListApprovals returns the human approvals a workflow asked for, oldest first
// (GET /v1/workflows/{workflowID}/approvals).
func (c *Client) ListApprovals(ctx context.Context, workflowID string) (*ApprovalList, error) {
	var out ApprovalList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "approvals"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkflowTrace returns the full trace of a workflow (GET /v1/workflows/{workflowID}/trace).
func (c *Client) GetWorkflowTrace(ctx context.Context, workflowID string) (*ExecutionTrace, error) {
	var out ExecutionTrace
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "trace"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkflowSnapshot returns a UI-ready view of a workflow
// (GET /v1/workflows/{workflowID}/snapshot).
func (c *Client) GetWorkflowSnapshot(ctx context.Context, workflowID string) (*ExecutionSnapshot, error) {
	var out ExecutionSnapshot
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "snapshot"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkflowSnapshotWithoutData returns the same view without the inputs and outputs of the steps
// (GET /v1/workflows/{workflowID}/snapshot?data=false). Use it to follow a run, or for a large one.
func (c *Client) GetWorkflowSnapshotWithoutData(ctx context.Context, workflowID string) (*ExecutionSnapshot, error) {
	var out ExecutionSnapshot
	query := url.Values{"data": {"false"}}
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows", workflowID, "snapshot"), query, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListWorkflows lists the workflow executions of every schema, newest first (GET /v1/workflows).
func (c *Client) ListWorkflows(ctx context.Context, opts ListWorkflowsOptions) (*ExecutionList, error) {
	q := executionsQuery(opts.ListExecutionsOptions)
	setString(q, "schemaId", opts.SchemaID)
	var out ExecutionList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "workflows"), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AISpend adds up what the AI nodes cost in a period (GET /v1/ai/spend).
func (c *Client) AISpend(ctx context.Context, opts AISpendOptions) (*AISpendReport, error) {
	q := url.Values{}
	setString(q, "from", opts.From)
	setString(q, "to", opts.To)
	setString(q, "groupBy", opts.GroupBy)
	setString(q, "schemaId", opts.SchemaID)
	setInt(q, "limit", opts.Limit)
	if opts.MetadataName != "" {
		q.Set("meta."+opts.MetadataName, opts.MetadataValue)
	}
	var out AISpendReport
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "ai", "spend"), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListExecutions lists the workflow executions of a schema
// (GET /v1/schemas/{schemaID}/executions).
func (c *Client) ListExecutions(ctx context.Context, schemaID string, opts ListExecutionsOptions) (*ExecutionList, error) {
	var out ExecutionList
	path := pathEscape("v1", "schemas", schemaID, "executions")
	if err := c.do(ctx, http.MethodGet, path, executionsQuery(opts), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func executionsQuery(opts ListExecutionsOptions) url.Values {
	q := url.Values{}
	setInt(q, "page", opts.Page)
	setInt(q, "size", opts.Size)
	setString(q, "status", opts.Status)
	setTime(q, "from", opts.From)
	setTime(q, "to", opts.To)
	setString(q, "environment", opts.Environment)
	setString(q, "error", opts.Error)
	setString(q, "parentId", opts.ParentID)
	for name, value := range opts.Metadata {
		q.Set("meta."+name, value)
	}
	return q
}

// ListSchemaTraces lists execution traces of a schema (GET /v1/schemas/{schemaID}/traces).
func (c *Client) ListSchemaTraces(ctx context.Context, schemaID string, opts ListTracesOptions) (*TraceList, error) {
	q := url.Values{}
	setInt(q, "limit", opts.Limit)
	setInt(q, "offset", opts.Offset)
	setString(q, "status", opts.Status)
	setTime(q, "since", opts.Since)
	var out TraceList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID, "traces"), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func setInt(q url.Values, key string, v int) {
	if v > 0 {
		q.Set(key, strconv.Itoa(v))
	}
}

func setString(q url.Values, key, v string) {
	if v != "" {
		q.Set(key, v)
	}
}

func setTime(q url.Values, key string, v time.Time) {
	if !v.IsZero() {
		q.Set(key, v.Format(time.RFC3339))
	}
}

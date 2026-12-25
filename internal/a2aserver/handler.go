package a2aserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	// startWait bounds the wait for a triggered workflow to be saved, and for a cancelled one to end.
	startWait     = 5 * time.Second
	cancelReason  = "canceled by the A2A caller"
	idempotencyNS = "a2a:"
)

// agentHandler answers the protocol's methods for one published schema and one caller.
type agentHandler struct {
	*server
	schema        *workflow.GraphSchema
	authorization string
}

var _ a2asrv.RequestHandler = (*agentHandler)(nil)

// SendMessage starts an execution, or answers the question of one, and waits a short time for it.
func (h *agentHandler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	if req.Message == nil || req.Message.ID == "" {
		return nil, fmt.Errorf("message and messageId are required: %w", a2a.ErrInvalidParams)
	}
	if req.Config != nil && req.Config.PushConfig != nil {
		return nil, a2a.ErrPushNotificationNotSupported
	}
	input, err := inputFrom(req.Message)
	if err != nil {
		return nil, err
	}
	var id string
	if req.Message.TaskID != "" {
		id, err = h.answer(ctx, req.Message, input)
	} else {
		id, err = h.start(ctx, req.Message, input)
	}
	if err != nil {
		return nil, err
	}
	wait := h.MaxWait
	if req.Config != nil && req.Config.ReturnImmediately {
		wait = 0
	}
	return h.await(ctx, id, wait, func(t *a2a.Task) bool {
		return t.Status.State.Terminal() || t.Status.State == a2a.TaskStateInputRequired
	})
}

// start triggers a new execution. The same message sent again gives the same execution.
func (h *agentHandler) start(ctx context.Context, message *a2a.Message, input map[string]any) (string, error) {
	// The key is made before a context is generated, which would make every retry look new.
	key := sha256.Sum256([]byte(h.schema.ID + "\x00" + message.ContextID + "\x00" + message.ID))
	contextID := message.ContextID
	if contextID == "" {
		contextID = a2a.NewContextID()
	}
	input["contextId"] = contextID
	var started dtos.TriggerWorkflowResponse
	if err := h.call(ctx, "/v1/workflows/trigger", dtos.TriggerWorkflowRequest{
		SchemaID:       h.schema.ID,
		IdempotencyKey: idempotencyNS + hex.EncodeToString(key[:]),
		Environment:    h.schema.A2A.Environment,
		Input:          input,
	}, &started); err != nil {
		return "", err
	}
	if !started.Deduplicated {
		h.contexts.set(started.WorkflowID, contextID)
	}
	// The workflow is saved right after the trigger answers. Without this wait a caller that reads
	// the task at once would be told that it does not exist.
	if _, err := h.await(ctx, started.WorkflowID, startWait, func(*a2a.Task) bool { return true }); err != nil {
		return "", err
	}
	return started.WorkflowID, nil
}

// answer gives the message to the wait node that asked for it.
func (h *agentHandler) answer(ctx context.Context, message *a2a.Message, input map[string]any) (string, error) {
	id := string(message.TaskID)
	exec, err := h.load(id)
	if err != nil {
		return "", err
	}
	if message.ContextID != "" && message.ContextID != exec.contextID {
		return "", fmt.Errorf("the task belongs to another context: %w", a2a.ErrInvalidParams)
	}
	if exec.question == nil {
		return "", fmt.Errorf("the task is not waiting for an answer: %w", a2a.ErrUnsupportedOperation)
	}
	input["contextId"] = exec.contextID
	path := "/v1/awakeables/" + url.PathEscape(exec.question.awakeableID) + "/resolve"
	return id, h.call(ctx, path, dtos.ResolveAwakeableRequest{Data: input}, nil)
}

// GetTask returns the task of an execution.
func (h *agentHandler) GetTask(_ context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	exec, err := h.load(string(req.ID))
	if err != nil {
		return nil, err
	}
	return h.task(exec), nil
}

// CancelTask cancels the execution and waits until it is over.
func (h *agentHandler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	id := string(req.ID)
	exec, err := h.load(id)
	if err != nil {
		return nil, err
	}
	if exec.workflow.State().IsTerminal() {
		return nil, a2a.ErrTaskNotCancelable
	}
	path := "/v1/workflows/" + url.PathEscape(id) + "/cancel"
	if err := h.call(ctx, path, dtos.CancelWorkflowRequest{Reason: cancelReason}, nil); err != nil {
		return nil, err
	}
	return h.await(ctx, id, startWait, func(t *a2a.Task) bool { return t.Status.State.Terminal() })
}

// await reads the task until done accepts it or the wait is over, and returns the last one read.
func (h *agentHandler) await(ctx context.Context, id string, wait time.Duration, done func(*a2a.Task) bool) (*a2a.Task, error) {
	return runwait.Poll(ctx, h.Waiting, id, wait, func() (*a2a.Task, bool, error) {
		exec, err := h.load(id)
		if err != nil {
			// The workflow is stored a moment after it is triggered.
			return nil, !errors.Is(err, a2a.ErrTaskNotFound), err
		}
		task := h.task(exec)
		return task, done(task), nil
	})
}

// call makes a POST to the engine's own API as the caller.
func (h *agentHandler) call(ctx context.Context, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return internalError(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw))
	if err != nil {
		return internalError(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if h.authorization != "" {
		req.Header.Set("Authorization", h.authorization)
	}
	rec := httptest.NewRecorder()
	h.API.ServeHTTP(rec, req)

	switch {
	case rec.Code >= 200 && rec.Code <= 299:
		if into == nil {
			return nil
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			return internalError(err)
		}
		return nil
	case rec.Code == http.StatusForbidden:
		return fmt.Errorf("the API key needs the write scope: %w", a2a.ErrUnauthorized)
	case rec.Code == http.StatusUnauthorized:
		return a2a.ErrUnauthenticated
	case rec.Code == http.StatusBadRequest && refusedInput(rec.Body.Bytes()) != "":
		return fmt.Errorf("%s: %w", refusedInput(rec.Body.Bytes()), a2a.ErrInvalidParams)
	case rec.Code == http.StatusConflict:
		var refused dtos.ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &refused)
		return fmt.Errorf("%s: %w", refused.Message, a2a.ErrUnsupportedOperation)
	default:
		return internalError(fmt.Errorf("%s answered %d: %s", path, rec.Code, rec.Body.String()))
	}
}

// refusedInput returns why the engine refused the input of a workflow, or nothing when the reply is
// about something else, which is not the caller's fault.
func refusedInput(body []byte) string {
	var refused dtos.ErrorResponse
	if json.Unmarshal(body, &refused) != nil || len(refused.Problems) == 0 {
		return ""
	}
	return refused.Message
}

// inputFrom turns a message into the input of the workflow: message is its text, and data its
// structured part.
func inputFrom(message *a2a.Message) (map[string]any, error) {
	var texts []string
	data := map[string]any{}
	for _, part := range message.Parts {
		if part == nil {
			continue
		}
		switch content := part.Content.(type) {
		case a2a.Text:
			texts = append(texts, string(content))
		case a2a.Data:
			object, ok := content.Value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("a data part must be a JSON object: %w", a2a.ErrUnsupportedContentType)
			}
			for k, v := range object {
				data[k] = v
			}
		default:
			return nil, fmt.Errorf("only text and data parts are accepted: %w", a2a.ErrUnsupportedContentType)
		}
	}
	if len(texts) == 0 && len(data) == 0 {
		return nil, fmt.Errorf("the message is empty: %w", a2a.ErrInvalidParams)
	}
	return map[string]any{
		"message":   strings.Join(texts, "\n"),
		"data":      data,
		"messageId": message.ID,
	}, nil
}

// execution is a workflow execution that an A2A caller started.
type execution struct {
	workflow  *workflow.Workflow
	contextID string
	question  *pendingQuestion
}

type pendingQuestion struct{ awakeableID, prompt string }

// load reads an execution. One of another schema, or that did not start here, is not found.
func (h *agentHandler) load(id string) (*execution, error) {
	wf, err := h.Workflows.Get(id)
	if errors.Is(err, repositories.ErrWorkflowNotFound) || (err == nil && wf == nil) {
		return nil, a2a.ErrTaskNotFound
	}
	if err != nil {
		return nil, internalError(err)
	}
	if wf.Graph().ID() != h.schema.ID {
		return nil, a2a.ErrTaskNotFound
	}
	exec := &execution{workflow: wf}
	if exec.contextID, err = h.contextID(wf); err != nil {
		return nil, internalError(err)
	}
	if exec.contextID == "" {
		return nil, a2a.ErrTaskNotFound
	}
	if exec.question, err = h.pendingQuestion(wf); err != nil {
		return nil, internalError(err)
	}
	return exec, nil
}

// contextID finds the context in the trigger input: in the output of the trigger node once that
// was saved, and before that in the journal.
func (h *agentHandler) contextID(wf *workflow.Workflow) (string, error) {
	id := wf.ID().String()
	if known := h.contexts.get(id); known != "" {
		return known, nil
	}
	trigger := wf.Graph().Trigger().ID()
	found := ""
	if output, ok := wf.AggregatedOutputSnapshot()[trigger].(map[string]any); ok {
		found, _ = output["contextId"].(string)
	}
	if found == "" {
		entries, err := h.Journals.LoadAll(id)
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if entry.Type == workflow.JournalStepStarted && entry.FunctionNodeID == trigger {
				found, _ = entry.Input["contextId"].(string)
				break
			}
		}
	}
	if found != "" {
		h.contexts.set(id, found)
	}
	return found, nil
}

// pendingQuestion returns the oldest wait that the schema says the caller answers.
func (h *agentHandler) pendingQuestion(wf *workflow.Workflow) (*pendingQuestion, error) {
	if len(h.schema.A2A.Questions) == 0 || wf.State().IsTerminal() {
		return nil, nil
	}
	pending, err := h.Awakeables.FindPending(wf.ID().String())
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	entries, err := h.Journals.LoadAll(wf.ID().String())
	if err != nil {
		return nil, err
	}
	nodes := make(map[string]string)
	for _, entry := range entries {
		if entry.Type == workflow.JournalStepStarted {
			nodes[entry.ExecID] = entry.FunctionNodeID
		}
	}
	for _, awakeable := range pending {
		for _, question := range h.schema.A2A.Questions {
			if nodes[awakeable.ExecID.String()] == question.Node {
				return &pendingQuestion{awakeableID: awakeable.ID, prompt: question.Prompt}, nil
			}
		}
	}
	return nil, nil
}

// ListTasks is not offered: an execution is only shown to whoever has its id.
func (h *agentHandler) ListTasks(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return nil, a2a.ErrUnsupportedOperation
}

// SendStreamingMessage is not offered, as the agent card says.
func (h *agentHandler) SendStreamingMessage(context.Context, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return unsupportedStream
}

// SubscribeToTask is not offered, as the agent card says.
func (h *agentHandler) SubscribeToTask(context.Context, *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return unsupportedStream
}

func unsupportedStream(yield func(a2a.Event, error) bool) { yield(nil, a2a.ErrUnsupportedOperation) }

// GetTaskPushConfig is not offered, as the agent card says.
func (h *agentHandler) GetTaskPushConfig(context.Context, *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	return nil, a2a.ErrPushNotificationNotSupported
}

// ListTaskPushConfigs is not offered, as the agent card says.
func (h *agentHandler) ListTaskPushConfigs(context.Context, *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	return nil, a2a.ErrPushNotificationNotSupported
}

// CreateTaskPushConfig is not offered, as the agent card says.
func (h *agentHandler) CreateTaskPushConfig(context.Context, *a2a.PushConfig) (*a2a.PushConfig, error) {
	return nil, a2a.ErrPushNotificationNotSupported
}

// DeleteTaskPushConfig is not offered, as the agent card says.
func (h *agentHandler) DeleteTaskPushConfig(context.Context, *a2a.DeleteTaskPushConfigRequest) error {
	return a2a.ErrPushNotificationNotSupported
}

// GetExtendedAgentCard is not offered: the public card is the whole card.
func (h *agentHandler) GetExtendedAgentCard(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	return nil, a2a.ErrExtendedCardNotConfigured
}

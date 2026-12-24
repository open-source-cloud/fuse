package a2a

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxOutputBytes caps the answer kept in node output, which is stored with the execution.
	maxOutputBytes = 1 << 20
	// maxPollFailures is how many checks in a row may fail before the node gives up.
	maxPollFailures = 5
)

var (
	// ErrMessageRequired is returned when send has neither a message nor data
	ErrMessageRequired = errors.New("message or data is required")
	// ErrTaskIDRequired is returned when the taskId input is missing
	ErrTaskIDRequired = errors.New("taskId is required")
	// ErrTaskFailed is returned when the agent's task failed, was canceled or was rejected
	ErrTaskFailed = errors.New("the agent's task did not complete")
)

// send sends a message and, unless wait is false, follows the task until it ends or needs input.
// It never holds one request open while the agent works, so proxies that cut long requests do no harm.
func (p *a2aPkg) send(ctx context.Context, execInfo *workflow.ExecutionInfo, remote *agent) (map[string]any, error) {
	message, err := messageFrom(execInfo)
	if err != nil {
		return nil, err
	}
	result, err := remote.client.SendMessage(ctx, &sdk.SendMessageRequest{
		Message: message,
		Config:  &sdk.SendMessageConfig{ReturnImmediately: true},
	})
	if err != nil {
		return nil, fmt.Errorf("send the message: %w", withoutURL(err))
	}
	switch r := result.(type) {
	case *sdk.Message:
		out := newOutput("", r.ContextID, sdk.TaskStateCompleted)
		out.add(r.Parts)
		return out.values(), nil
	case *sdk.Task:
		if wait, isBool := execInfo.Input.Get("wait").(bool); isBool && !wait {
			return taskOutput(r), taskError(r)
		}
		task, err := p.follow(ctx, remote, r)
		if err != nil {
			return taskOutput(task), err
		}
		return taskOutput(task), taskError(task)
	default:
		return nil, fmt.Errorf("the agent answered with an unknown result %T", result)
	}
}

func (p *a2aPkg) getTask(ctx context.Context, execInfo *workflow.ExecutionInfo, remote *agent) (map[string]any, error) {
	id, err := taskIDFrom(execInfo)
	if err != nil {
		return nil, err
	}
	task, err := remote.client.GetTask(ctx, &sdk.GetTaskRequest{ID: id})
	if err != nil {
		return nil, fmt.Errorf("read the task: %w", withoutURL(err))
	}
	return taskOutput(task), nil
}

func (p *a2aPkg) cancelTask(ctx context.Context, execInfo *workflow.ExecutionInfo, remote *agent) (map[string]any, error) {
	id, err := taskIDFrom(execInfo)
	if err != nil {
		return nil, err
	}
	task, err := remote.client.CancelTask(ctx, &sdk.CancelTaskRequest{ID: id})
	if err != nil {
		return nil, fmt.Errorf("cancel the task: %w", withoutURL(err))
	}
	return taskOutput(task), nil
}

func taskIDFrom(execInfo *workflow.ExecutionInfo) (sdk.TaskID, error) {
	id := strings.TrimSpace(execInfo.Input.GetStr("taskId"))
	if id == "" {
		return "", ErrTaskIDRequired
	}
	return sdk.TaskID(id), nil
}

// messageFrom builds the message. Its id is the same each time this step runs, so an agent that
// recognizes repeated messages does not do the work twice when a step resumes after a restart.
func messageFrom(execInfo *workflow.ExecutionInfo) (*sdk.Message, error) {
	input := execInfo.Input
	var parts []*sdk.Part
	if text := input.GetStr("message"); text != "" {
		parts = append(parts, sdk.NewTextPart(text))
	}
	data, err := input.GetObject("data")
	if err != nil {
		return nil, err
	}
	if len(data) > 0 {
		parts = append(parts, sdk.NewDataPart(data))
	}
	if len(parts) == 0 {
		return nil, ErrMessageRequired
	}
	message := sdk.NewMessage(sdk.MessageRoleUser, parts...)
	step := string(execInfo.WorkflowID) + "/" + execInfo.ExecID.String()
	message.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(step)).String()
	message.ContextID = input.GetStr("contextId")
	message.TaskID = sdk.TaskID(input.GetStr("taskId"))
	return message, nil
}

// follow checks the task until it ends or waits for someone. It returns the last task it saw.
func (p *a2aPkg) follow(ctx context.Context, remote *agent, task *sdk.Task) (*sdk.Task, error) {
	wait, failures := p.PollEvery, 0
	for isWorking(task.Status.State) {
		select {
		case <-ctx.Done():
			return task, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*3/2, p.PollEvery*pollSlowdown)

		latest, err := remote.client.GetTask(ctx, &sdk.GetTaskRequest{ID: task.ID})
		if err == nil {
			task, failures = latest, 0
			continue
		}
		failures++
		if failures >= maxPollFailures || errors.Is(err, sdk.ErrTaskNotFound) {
			return task, fmt.Errorf("read the task: %w", withoutURL(err))
		}
	}
	return task, nil
}

func isWorking(state sdk.TaskState) bool {
	return !state.Terminal() && state != sdk.TaskStateInputRequired && state != sdk.TaskStateAuthRequired
}

func taskError(task *sdk.Task) error {
	state := task.Status.State
	if state.Terminal() && state != sdk.TaskStateCompleted {
		return fmt.Errorf("%w: %s", ErrTaskFailed, stateName(state))
	}
	return nil
}

// stateName is the short name of a state, such as input-required.
func stateName(state sdk.TaskState) string {
	name := strings.TrimPrefix(state.String(), "TASK_STATE_")
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

func taskOutput(task *sdk.Task) map[string]any {
	out := newOutput(string(task.ID), task.ContextID, task.Status.State)
	for _, artifact := range task.Artifacts {
		if artifact != nil {
			out.add(artifact.Parts)
		}
	}
	// The status message is the question of a task that needs input, the reason of a failed one,
	// and for some agents the answer itself.
	if message := task.Status.Message; message != nil && (len(task.Artifacts) == 0 || task.Status.State != sdk.TaskStateCompleted) {
		out.add(message.Parts)
	}
	return out.values()
}

// output collects the parts of an answer, up to maxOutputBytes.
type output struct {
	taskID, contextID, state string
	texts                    []string
	data, files              []any
	left                     int
	truncated                bool
}

func newOutput(taskID, contextID string, state sdk.TaskState) *output {
	return &output{
		taskID: taskID, contextID: contextID, state: stateName(state),
		data: []any{}, files: []any{}, left: maxOutputBytes,
	}
}

func (o *output) add(parts sdk.ContentParts) {
	for _, part := range parts {
		if part == nil {
			continue
		}
		switch content := part.Content.(type) {
		case sdk.Text:
			o.addText(string(content))
		case sdk.Data:
			if raw, err := json.Marshal(content.Value); err == nil && o.fits(len(raw)) {
				o.data = append(o.data, content.Value)
			}
		case sdk.URL:
			o.addFile(part, "url", string(content))
		case sdk.Raw:
			o.addFile(part, "content", base64.StdEncoding.EncodeToString(content))
		}
	}
}

func (o *output) addText(text string) {
	if len(text) > o.left {
		cut := o.left
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text, o.truncated = text[:cut], true
	}
	o.left -= len(text)
	if text != "" {
		o.texts = append(o.texts, text)
	}
}

func (o *output) addFile(part *sdk.Part, field, value string) {
	if o.fits(len(value)) {
		o.files = append(o.files, map[string]any{"name": part.Filename, "mediaType": part.MediaType, field: value})
	}
}

// fits takes size bytes from what is left, or notes that something was left out.
func (o *output) fits(size int) bool {
	if size > o.left {
		o.truncated = true
		return false
	}
	o.left -= size
	return true
}

func (o *output) values() map[string]any {
	return map[string]any{
		"taskId":    o.taskID,
		"contextId": o.contextID,
		"state":     o.state,
		"text":      strings.Join(o.texts, "\n"),
		"data":      o.data,
		"files":     o.files,
		"truncated": o.truncated,
	}
}

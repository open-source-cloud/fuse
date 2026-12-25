package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/failure"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	fusehttp "github.com/open-source-cloud/fuse/pkg/http"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// FailureNoticeHeader is on every webhook notice, also on those about the end of a run. A workflow
// started by a request that has it sends no notice, so notices cannot make a loop.
const FailureNoticeHeader = "X-Fuse-Failure-Notice"

const (
	noticeTimeout = time.Minute
	// maxTemplateText keeps an error within what a WhatsApp template variable accepts.
	maxTemplateText = 500
)

// send delivers one notice through its channel.
func (n *DefaultFailureNotifier) send(f *failure.Failure, notice failure.Notice) (err error) {
	wf, err := n.Workflows.Get(f.WorkflowID.String())
	if err != nil {
		return fmt.Errorf("load the workflow: %w", err)
	}
	list, environment := n.destinations(wf)
	if notice.Position >= len(list) || list[notice.Position].Channel != notice.Channel {
		return errNoticeConfigChanged
	}

	ctx, cancel := context.WithTimeout(context.Background(), noticeTimeout)
	defer cancel()
	r := &noticeRenderer{
		values:  n.values(wf, f),
		resolve: secrets.NewResolver(n.Secrets, environment),
		ctx:     ctx, workflowID: f.WorkflowID.String(),
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
		err = r.redact(err)
	}()

	input, err := r.input(list[notice.Position].Input)
	if err != nil {
		return err
	}
	switch notice.Channel {
	case internalworkflow.NotifyEmail:
		setDefault(input, "subject", r.values["title"])
		if input["html"] == nil {
			setDefault(input, "text", r.values["message"])
		}
		input["subject"] = oneLine(fmt.Sprint(input["subject"])) // an error can have line breaks
		return n.call(ctx, f, "fuse/pkg/email", "send", input)
	case internalworkflow.NotifyTelegram:
		setDefault(input, "text", r.values["message"])
		return n.call(ctx, f, "fuse/pkg/telegram", "send-message", input)
	case internalworkflow.NotifyWhatsApp:
		if input["template"] != nil {
			setDefault(input, "variables", []any{oneLine(r.values["workflowName"]), truncateText(oneLine(r.values["error"]), maxTemplateText)})
			return n.call(ctx, f, "fuse/pkg/whatsapp", "send-template", input)
		}
		setDefault(input, "text", r.values["message"])
		return n.call(ctx, f, "fuse/pkg/whatsapp", "send-text", input)
	case internalworkflow.NotifyWebhook:
		return postNotice(ctx, input, r.values)
	}
	return fmt.Errorf("unknown channel %q", notice.Channel)
}

// values are what {{failure.FIELD}} can name.
func (n *DefaultFailureNotifier) values(wf *internalworkflow.Workflow, f *failure.Failure) map[string]string {
	schema := wf.Schema()
	v := map[string]string{
		"workflowId":   f.WorkflowID.String(),
		"schemaId":     schema.ID,
		"workflowName": schema.Name,
		"environment":  wf.Environment(),
		"nodeId":       f.NodeID,
		"error":        f.Error,
		"failedAt":     f.FailedAt.UTC().Format(time.RFC3339),
		"title":        "Workflow failed: " + schema.Name,
	}
	lines := []string{v["title"], "", "Error: " + f.Error}
	if f.NodeID != "" {
		lines = append(lines, "Step: "+f.NodeID)
	}
	lines = append(lines, "Schema: "+schema.ID, "Execution: "+v["workflowId"], "Environment: "+v["environment"], "Time: "+v["failedAt"])
	if n.PublicURL != "" {
		lines = append(lines, "Trace: "+strings.TrimRight(n.PublicURL, "/")+"/v1/workflows/"+v["workflowId"]+"/trace")
	}
	v["message"] = strings.Join(lines, "\n")
	return v
}

// call runs the function a workflow node would use for the same channel.
func (n *DefaultFailureNotifier) call(ctx context.Context, f *failure.Failure, packageID, functionID string, args map[string]any) error {
	pkg, err := n.Packages.Get(packageID)
	if err != nil {
		return err
	}
	input, err := workflow.NewFunctionInputWith(args)
	if err != nil {
		return err
	}
	result, err := pkg.ExecuteFunctionSync(packageID+"/"+functionID, workflow.NewExecutionInfo(f.WorkflowID, "", "", input).WithContext(ctx))
	if err != nil {
		return err
	}
	if result.Output.Status != workflow.FunctionSuccess {
		return fmt.Errorf("%v", result.Output.Data["error"])
	}
	return nil
}

func postNotice(ctx context.Context, input map[string]any, values map[string]string) error {
	address, _ := input["url"].(string)
	headers := map[string]string{"Content-Type": "application/json"}
	if custom, ok := input["headers"].(map[string]any); ok {
		for name, value := range custom {
			headers[http.CanonicalHeaderKey(name)] = fmt.Sprint(value)
		}
	}

	body, isText := input["body"].(string)
	if !isText {
		payload := input["body"]
		if payload == nil {
			payload = map[string]any{
				"event": "workflow.failed", "workflowId": values["workflowId"], "schemaId": values["schemaId"],
				"workflowName": values["workflowName"], "environment": values["environment"], "nodeId": values["nodeId"],
				"error": values["error"], "failedAt": values["failedAt"], "message": values["message"],
			}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = string(raw)
	}

	return postJSON(ctx, address, headers, body, noticeTimeout)
}

// postJSON sends a notice to a webhook. Redirects are not followed: the headers can hold a key meant
// for this address only.
func postJSON(ctx context.Context, address string, headers map[string]string, body string, timeout time.Duration) error {
	headers[FailureNoticeHeader] = "true"
	client := fusehttp.NewClientWithOptions(address, fusehttp.ClientOptions{Timeout: timeout})
	resp, err := client.SendRequest(&fusehttp.Request{Method: http.MethodPost, Body: body, Headers: headers, Context: ctx})
	if err != nil {
		// The error of the HTTP client quotes the address, which is a key on many chat webhooks.
		if urlErr := (*url.Error)(nil); errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("call the webhook: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the webhook answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// noticeRenderer fills in the inputs of a destination.
type noticeRenderer struct {
	ctx        context.Context
	workflowID string
	resolve    secrets.Resolver
	values     map[string]string
	revealed   []string
}

func (r *noticeRenderer) input(in map[string]any) (map[string]any, error) {
	out, err := r.render(in)
	if err != nil {
		return nil, err
	}
	rendered, _ := out.(map[string]any)
	return rendered, nil
}

func (r *noticeRenderer) render(v any) (any, error) {
	switch v := v.(type) {
	case string:
		return r.text(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			var err error
			if out[i], err = r.render(item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			var err error
			if out[key], err = r.render(item); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

// text resolves the references first and fills in the failure last, so an error message that holds
// a reference is never resolved.
func (r *noticeRenderer) text(s string) (string, error) {
	reveal := func(name string) (string, error) {
		value, err := r.resolve.Resolve(r.ctx, r.workflowID, name)
		if err != nil {
			return "", err
		}
		r.revealed = append(r.revealed, value.Reveal())
		return value.Reveal(), nil
	}
	s, err := secrets.ReplaceSecretRefs(s, reveal)
	if err != nil {
		return "", err
	}
	if s, err = secrets.ReplaceCredentialRefs(s, reveal); err != nil {
		return "", err
	}
	pairs := make([]string, 0, 2*len(r.values))
	for name, value := range r.values {
		pairs = append(pairs, "{{failure."+name+"}}", value)
	}
	return strings.NewReplacer(pairs...).Replace(s), nil
}

// redact hides the secrets used in the notice, which an HTTP error can quote.
func (r *noticeRenderer) redact(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, secret := range r.revealed {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, secrets.RedactedMarker)
		}
	}
	return errors.New(text)
}

func setDefault(input map[string]any, name string, value any) {
	if v := input[name]; v == nil || v == "" {
		input[name] = value
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

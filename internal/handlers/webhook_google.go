package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"google.golang.org/api/idtoken"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/queue"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	// pubSubSaveTimeout is how long a push waits for its workflow. It is below the default ack
	// deadline of Pub/Sub (10 seconds).
	pubSubSaveTimeout = 5 * time.Second
	pubSubPollEvery   = 25 * time.Millisecond
)

type (
	// googleTokenValidator checks the signature, the expiry and the audience of a Google ID token.
	googleTokenValidator func(ctx context.Context, token, audience string) (*idtoken.Payload, error)

	// workflowExister is the part of the workflow repository the webhook needs.
	workflowExister interface {
		Exists(id string) bool
	}

	// pubSubPush is the body of a Pub/Sub push request.
	pubSubPush struct {
		Message *struct {
			Data        []byte            `json:"data"`
			Attributes  map[string]string `json:"attributes"`
			MessageID   string            `json:"messageId"`
			PublishTime time.Time         `json:"publishTime"`
		} `json:"message"`
		DeliveryAttempt int `json:"deliveryAttempt"`
	}
)

// verifyGoogle checks that the request comes from the configured service account. Any Google customer
// can make a token for any audience, so the account is what matters.
func verifyGoogle(ctx context.Context, validate googleTokenValidator, cfg *internalworkflow.WebhookVerify, header http.Header) error {
	token, ok := strings.CutPrefix(header.Get("Authorization"), "Bearer ")
	if !ok || cfg.Audience == "" || cfg.ServiceAccount == "" {
		return errInvalidSignature
	}
	payload, err := validate(ctx, token, cfg.Audience)
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalidSignature, err)
	}
	email, _ := payload.Claims["email"].(string)
	verified, _ := payload.Claims["email_verified"].(bool)
	issued := payload.Issuer == "https://accounts.google.com" || payload.Issuer == "accounts.google.com"
	if !issued || !verified || !strings.EqualFold(email, cfg.ServiceAccount) {
		return errInvalidSignature
	}
	return nil
}

// handlePubSub starts the workflow of a pushed message. It answers 200, which acks the message, only
// when the workflow is saved. On any other answer Pub/Sub sends the message again.
func (h *WebhookHandler) handlePubSub(ctx context.Context, w http.ResponseWriter, schemaID, environment string, body []byte) error {
	msg, err := pubSubMessage(body)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	workflowID := queue.WorkflowID(schemaID, msg)
	if !h.workflows.Exists(workflowID.String()) {
		trigger := messaging.NewTriggerWorkflowWithInputAndEnvMessage(schemaID, workflowID, queue.Input(queue.DriverPubSub, msg), environment)
		if err := h.Send(WorkflowSupervisorName, trigger); err != nil {
			return h.SendInternalError(w, err)
		}
		if err := queue.WaitSaved(ctx, h.workflows.Exists, workflowID, pubSubSaveTimeout, pubSubPollEvery); err != nil {
			return writeText(w, http.StatusServiceUnavailable, "text/plain; charset=utf-8", "the workflow is not saved yet")
		}
	}
	return h.SendJSON(w, http.StatusOK, dtos.TriggerWorkflowResponse{
		SchemaID:   schemaID,
		WorkflowID: workflowID.String(),
		Code:       "OK",
	})
}

func pubSubMessage(body []byte) (queue.Message, error) {
	var push pubSubPush
	if err := json.Unmarshal(body, &push); err != nil || push.Message == nil || push.Message.MessageID == "" {
		return queue.Message{}, errors.New("the body is not a Pub/Sub push message")
	}
	return queue.Message{
		ID:            push.Message.MessageID,
		Body:          push.Message.Data,
		Attributes:    push.Message.Attributes,
		PublishedAt:   push.Message.PublishTime,
		DeliveryCount: push.DeliveryAttempt,
	}, nil
}

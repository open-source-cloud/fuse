package queue

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// workflowNamespace scopes the workflow ids derived from messages.
var workflowNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://github.com/open-source-cloud/fuse/queue-trigger"))

// WorkflowID derives the workflow id from the schema and the message, so every replica
// and every redelivery of one message names the same workflow. The workflow handler claims
// the id before it runs (ADR-0018), so two replicas that receive the same message start it once.
func WorkflowID(schemaID string, msg Message) workflow.ID {
	return workflow.ID(uuid.NewSHA1(workflowNamespace, []byte(schemaID+"\x00"+identity(msg))).String())
}

func identity(msg Message) string {
	if msg.ID != "" {
		return "id:" + msg.ID
	}
	return fmt.Sprintf("sha:%x", sha256.Sum256(msg.Body))
}

// Input is the trigger input for a message. A JSON body is decoded so edges can map
// its fields ("start.body.orderId"); any other body is passed as text.
func Input(driver string, msg Message) map[string]any {
	var body any
	if json.Unmarshal(msg.Body, &body) != nil {
		body = string(msg.Body)
	}
	attrs := make(map[string]any, len(msg.Attributes))
	for k, v := range msg.Attributes {
		attrs[k] = v
	}
	in := map[string]any{
		"messageId":     msg.ID,
		"body":          body,
		"attributes":    attrs,
		"deliveryCount": msg.DeliveryCount,
		"driver":        driver,
	}
	if !msg.PublishedAt.IsZero() {
		in["publishedAt"] = msg.PublishedAt.UTC().Format(time.RFC3339Nano)
	}
	return in
}

// WaitSaved waits until the workflow is saved, which is when its message may be acked.
func WaitSaved(ctx context.Context, exists func(id string) bool, id workflow.ID, timeout, pollEvery time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		if exists(id.String()) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("workflow %s was not created within %s", id, timeout)
		case <-tick.C:
		}
	}
}

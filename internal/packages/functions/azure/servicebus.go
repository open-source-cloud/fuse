package azure

import (
	"context"
	"errors"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ErrNoServiceBusAuth is returned when neither a connection string nor a namespace is set
var ErrNoServiceBusAuth = errors.New("set connectionString or namespace")

// sbSender is the part of the Service Bus sender the publisher uses.
type sbSender interface {
	SendMessage(ctx context.Context, message *azservicebus.Message, options *azservicebus.SendMessageOptions) error
	Close(ctx context.Context) error
}

type serviceBusPublisher struct {
	newSender   func(queue string) (sbSender, error)
	close       func(ctx context.Context) error
	sessionID   string
	contentType string
}

func openServiceBus(_ context.Context, input *workflow.FunctionInput) (cloud.Publisher, error) {
	var client *azservicebus.Client
	var err error
	switch {
	case input.GetStr("connectionString") != "":
		client, err = azservicebus.NewClientFromConnectionString(input.GetStr("connectionString"), nil)
	case input.GetStr("namespace") != "":
		cred, credErr := azidentity.NewDefaultAzureCredential(nil)
		if credErr != nil {
			return nil, fmt.Errorf("servicebus default credential: %w", credErr)
		}
		client, err = azservicebus.NewClient(input.GetStr("namespace"), cred, nil)
	default:
		return nil, ErrNoServiceBusAuth
	}
	if err != nil {
		return nil, fmt.Errorf("servicebus client: %w", err)
	}
	return &serviceBusPublisher{
		newSender:   func(queue string) (sbSender, error) { return client.NewSender(queue, nil) },
		close:       client.Close,
		sessionID:   input.GetStr("sessionId"),
		contentType: input.GetStr("contentType"),
	}, nil
}

func (p *serviceBusPublisher) Publish(ctx context.Context, queue string, body []byte, attrs map[string]string) (string, error) {
	if p.close != nil {
		defer func() { _ = p.close(ctx) }()
	}
	sender, err := p.newSender(queue)
	if err != nil {
		return "", fmt.Errorf("servicebus sender: %w", err)
	}
	defer func() { _ = sender.Close(ctx) }()
	id := uuid.NewString()
	msg := &azservicebus.Message{Body: body, MessageID: &id}
	if p.sessionID != "" {
		msg.SessionID = &p.sessionID
	}
	if p.contentType != "" {
		msg.ContentType = &p.contentType
	}
	if len(attrs) > 0 {
		msg.ApplicationProperties = make(map[string]any, len(attrs))
		for k, v := range attrs {
			msg.ApplicationProperties[k] = v
		}
	}
	if err := sender.SendMessage(ctx, msg, nil); err != nil {
		return "", fmt.Errorf("servicebus send: %w", err)
	}
	return id, nil
}

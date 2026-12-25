package azure

import (
	"context"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
)

type FakeSender struct {
	Queue string
	Sent  *azservicebus.Message
}

func (f *FakeSender) SendMessage(_ context.Context, m *azservicebus.Message, _ *azservicebus.SendMessageOptions) error {
	f.Sent = m
	return nil
}

func (f *FakeSender) Close(context.Context) error { return nil }

// PublishWithFake sends through a fake sender, the way openServiceBus would through the SDK.
func PublishWithFake(ctx context.Context, f *FakeSender, queue string, body []byte, attrs map[string]string, sessionID string) (string, error) {
	p := &serviceBusPublisher{
		newSender: func(q string) (sbSender, error) { f.Queue = q; return f, nil },
		sessionID: sessionID,
	}
	return p.Publish(ctx, queue, cloud.Message{Body: body, Attributes: attrs})
}

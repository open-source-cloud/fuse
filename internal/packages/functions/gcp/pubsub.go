package gcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"cloud.google.com/go/pubsub/v2"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"google.golang.org/api/option"
)

// ErrProjectRequired is returned when topic is a short id and project is empty
var ErrProjectRequired = errors.New("project is required when topic is not a full projects/<project>/topics/<id> name")

type pubsubPublisher struct {
	project     string
	orderingKey string
	opts        []option.ClientOption
}

func openPubSub(_ context.Context, input *workflow.FunctionInput) (cloud.Publisher, error) {
	return &pubsubPublisher{project: input.GetStr("project"), orderingKey: input.GetStr("orderingKey"), opts: clientOptions(input)}, nil
}

func (p *pubsubPublisher) Publish(ctx context.Context, topic string, body []byte, attrs map[string]string) (string, error) {
	project := p.project
	if parts := strings.Split(topic, "/"); len(parts) == 4 && parts[0] == "projects" && parts[2] == "topics" {
		project = parts[1]
	}
	if project == "" {
		return "", ErrProjectRequired
	}
	client, err := pubsub.NewClient(ctx, project, p.opts...)
	if err != nil {
		return "", fmt.Errorf("pubsub client: %w", err)
	}
	defer func() { _ = client.Close() }()
	pub := client.Publisher(topic)
	defer pub.Stop()
	if p.orderingKey != "" {
		pub.EnableMessageOrdering = true
	}
	id, err := pub.Publish(ctx, &pubsub.Message{Data: body, Attributes: attrs, OrderingKey: p.orderingKey}).Get(ctx)
	if err != nil {
		return "", fmt.Errorf("pubsub publish: %w", err)
	}
	return id, nil
}

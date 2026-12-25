package aws

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const stringType = "String"

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return aws.String(s)
}

// deduplicationID gives a message of a FIFO queue or topic the key of its step, so that a repeated step
// adds no second message within the five minutes AWS looks back. Others refuse the field.
func deduplicationID(target, chosen, stepKey string) string {
	if chosen == "" && strings.HasSuffix(target, ".fifo") {
		return stepKey
	}
	return chosen
}

type sqsPublisher struct {
	client                   *sqs.Client
	groupID, deduplicationID string
	delay                    int
}

func openSQS(ctx context.Context, input *workflow.FunctionInput) (cloud.Publisher, error) {
	cfg, err := loadConfig(ctx, input)
	if err != nil {
		return nil, err
	}
	endpoint := input.GetStr("endpoint")
	return &sqsPublisher{
		client: sqs.NewFromConfig(cfg, func(o *sqs.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
		}),
		groupID: input.GetStr("groupId"), deduplicationID: input.GetStr("deduplicationId"), delay: input.GetInt("delaySeconds"),
	}, nil
}

func (p *sqsPublisher) Publish(ctx context.Context, queueURL string, msg cloud.Message) (string, error) {
	in := &sqs.SendMessageInput{
		QueueUrl: aws.String(queueURL), MessageBody: aws.String(string(msg.Body)),
		MessageGroupId: optional(p.groupID), MessageDeduplicationId: optional(deduplicationID(queueURL, p.deduplicationID, msg.Key)),
		DelaySeconds: int32(min(max(p.delay, 0), 900)), //nolint:gosec // bounded to 900
	}
	if len(msg.Attributes) > 0 {
		in.MessageAttributes = make(map[string]sqstypes.MessageAttributeValue, len(msg.Attributes))
		for k, v := range msg.Attributes {
			in.MessageAttributes[k] = sqstypes.MessageAttributeValue{DataType: aws.String(stringType), StringValue: aws.String(v)}
		}
	}
	out, err := p.client.SendMessage(ctx, in)
	if err != nil {
		return "", fmt.Errorf("sqs send: %w", err)
	}
	return aws.ToString(out.MessageId), nil
}

type snsPublisher struct {
	client           *sns.Client
	subject, groupID string
}

func openSNS(ctx context.Context, input *workflow.FunctionInput) (cloud.Publisher, error) {
	cfg, err := loadConfig(ctx, input)
	if err != nil {
		return nil, err
	}
	endpoint := input.GetStr("endpoint")
	return &snsPublisher{
		client: sns.NewFromConfig(cfg, func(o *sns.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
		}),
		subject: input.GetStr("subject"), groupID: input.GetStr("groupId"),
	}, nil
}

func (p *snsPublisher) Publish(ctx context.Context, topicArn string, msg cloud.Message) (string, error) {
	in := &sns.PublishInput{
		TopicArn: aws.String(topicArn), Message: aws.String(string(msg.Body)),
		Subject: optional(p.subject), MessageGroupId: optional(p.groupID),
		MessageDeduplicationId: optional(deduplicationID(topicArn, "", msg.Key)),
	}
	if len(msg.Attributes) > 0 {
		in.MessageAttributes = make(map[string]snstypes.MessageAttributeValue, len(msg.Attributes))
		for k, v := range msg.Attributes {
			in.MessageAttributes[k] = snstypes.MessageAttributeValue{DataType: aws.String(stringType), StringValue: aws.String(v)}
		}
	}
	out, err := p.client.Publish(ctx, in)
	if err != nil {
		return "", fmt.Errorf("sns publish: %w", err)
	}
	return aws.ToString(out.MessageId), nil
}

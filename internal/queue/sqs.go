package queue

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// sqsAPI is the part of the SQS client the consumer uses.
type sqsAPI interface {
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
	ChangeMessageVisibility(ctx context.Context, in *sqs.ChangeMessageVisibilityInput, opts ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error)
}

type sqsConsumer struct {
	api         sqsAPI
	queueURL    string
	concurrency int
	wait        int32
	retryDelay  time.Duration
	logf        func(format string, args ...any)
}

func newSQS(ctx context.Context, cfg Config) (*sqsConsumer, error) {
	if cfg.Queue == "" {
		return nil, errors.New("sqs: queue (the queue URL) is required")
	}
	opts := []func(*awsconfig.LoadOptions) error{}
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	if id := cfg.Credentials["accessKeyId"]; id != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(id, cfg.Credentials["secretAccessKey"], cfg.Credentials["sessionToken"])))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("sqs: load config: %w", err)
	}
	client := sqs.NewFromConfig(awsCfg, func(o *sqs.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	c := newSQSConsumer(client, cfg.Queue, cfg.Concurrency)
	c.logf = cfg.logf()
	return c, nil
}

func newSQSConsumer(api sqsAPI, queueURL string, concurrency int) *sqsConsumer {
	return &sqsConsumer{api: api, queueURL: queueURL, concurrency: concurrency, wait: 20, retryDelay: 5 * time.Second, logf: Config{}.logf()}
}

func (c *sqsConsumer) Run(ctx context.Context, h Handler) error {
	sem := make(chan struct{}, c.concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		out, err := c.api.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:                    aws.String(c.queueURL),
			MaxNumberOfMessages:         int32(min(c.concurrency, 10)), //nolint:gosec // bounded by 10
			WaitTimeSeconds:             c.wait,
			MessageAttributeNames:       []string{"All"},
			MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameAll},
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("sqs: receive: %w", err)
		}
		for _, m := range out.Messages {
			sem <- struct{}{}
			wg.Add(1)
			go func(m types.Message) {
				defer func() { <-sem; wg.Done() }()
				c.handle(ctx, h, m)
			}(m)
		}
	}
	return nil
}

func (c *sqsConsumer) handle(ctx context.Context, h Handler, m types.Message) {
	msg := sqsMessage(m)
	err := h(ctx, msg)
	sctx, cancel := settleContext()
	defer cancel()
	if err == nil {
		if _, dErr := c.api.DeleteMessage(sctx, &sqs.DeleteMessageInput{QueueUrl: aws.String(c.queueURL), ReceiptHandle: m.ReceiptHandle}); dErr != nil {
			c.logf("sqs: delete message %s (it will be redelivered): %v", msg.ID, dErr)
		}
		return
	}
	// Make the message visible again after a short delay instead of the full visibility timeout.
	if _, vErr := c.api.ChangeMessageVisibility(sctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl: aws.String(c.queueURL), ReceiptHandle: m.ReceiptHandle,
		VisibilityTimeout: int32(c.retryDelay / time.Second), //nolint:gosec // a few seconds
	}); vErr != nil {
		c.logf("sqs: release message %s after %v: %v", msg.ID, err, vErr)
	}
}

func sqsMessage(m types.Message) Message {
	msg := Message{ID: aws.ToString(m.MessageId), Body: []byte(aws.ToString(m.Body)), Attributes: map[string]string{}}
	for k, v := range m.MessageAttributes {
		if v.StringValue != nil {
			msg.Attributes[k] = *v.StringValue
		}
	}
	if n, err := strconv.Atoi(m.Attributes[string(types.MessageSystemAttributeNameApproximateReceiveCount)]); err == nil {
		msg.DeliveryCount = n
	}
	if ms, err := strconv.ParseInt(m.Attributes[string(types.MessageSystemAttributeNameSentTimestamp)], 10, 64); err == nil {
		msg.PublishedAt = time.UnixMilli(ms).UTC()
	}
	return msg
}

func (c *sqsConsumer) Close() error { return nil }

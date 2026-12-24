//go:build e2e

package e2e

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// awsEmulator returns the address of the AWS emulator as the test sees it (E2E_AWS_ENDPOINT) and
// as the engine sees it (E2E_AWS_ENGINE_ENDPOINT, the compose service by default).
func awsEmulator(t *testing.T) (fromTest, fromEngine string) {
	t.Helper()
	fromTest = requireEnv(t, "E2E_AWS_ENDPOINT")
	if fromEngine = os.Getenv("E2E_AWS_ENGINE_ENDPOINT"); fromEngine == "" {
		fromEngine = "http://aws:4566"
	}
	return fromTest, fromEngine
}

// TestE2E_queueTrigger_runsOncePerMessageAndPublishes sends messages to an SQS queue that starts
// a workflow, which publishes to an SNS topic that delivers to a second queue. Every node of the
// stack consumes the first queue, so each message must still start one run only.
func TestE2E_queueTrigger_runsOncePerMessageAndPublishes(t *testing.T) {
	t.Parallel()
	const (
		region   = "us-east-1"
		schemaID = "e2e-queue-trigger"
		secret   = "test"
		messages = 6
	)
	fromTest, fromEngine := awsEmulator(t)
	c := featureClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg := aws.Config{
		Region: region, BaseEndpoint: aws.String(fromTest),
		Credentials: credentials.NewStaticCredentialsProvider(secret, secret, ""),
	}
	queues, topics := sqs.NewFromConfig(cfg), sns.NewFromConfig(cfg)
	in, err := queues.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("e2e-in")})
	require.NoError(t, err)
	out, err := queues.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("e2e-out")})
	require.NoError(t, err)
	outAttributes, err := queues.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: out.QueueUrl, AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	require.NoError(t, err)
	topic, err := topics.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String("e2e-topic")})
	require.NoError(t, err)
	_, err = topics.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn: topic.TopicArn, Protocol: aws.String("sqs"), Endpoint: aws.String(outAttributes.Attributes["QueueArn"]),
		Attributes: map[string]string{"RawMessageDelivery": "true"},
	})
	require.NoError(t, err)

	_, err = c.UpsertCredential(ctx, "e2e-aws", "", fuse.UpsertCredentialRequest{
		Type: "aws", Fields: map[string]string{"accessKeyId": secret, "secretAccessKey": secret},
	})
	require.NoError(t, err)
	schema := chain("queue", step{"publish", "fuse/pkg/aws/sns-publish", inputs{
		"region": region, "endpoint": fromEngine, "topicArn": *topic.TopicArn, "body": from("start.body.orderId"),
	}})
	schema.ID = schemaID
	for _, field := range []string{"accessKeyId", "secretAccessKey"} {
		schema.Edges[0].Input = append(schema.Edges[0].Input, fuse.InputMapping{
			Source: fuse.SourceCredential, Variable: "e2e-aws." + field, MapTo: field,
		})
	}
	schema.TriggerConfig = &fuse.TriggerConfig{Type: "queue", Queue: &fuse.QueueTrigger{
		Driver: "sqs", Queue: *in.QueueUrl, Region: region, Endpoint: fromEngine, Credential: "e2e-aws",
	}}
	_, err = c.UpsertSchema(ctx, schemaID, schema)
	require.NoError(t, err)

	want := make([]string, 0, messages)
	for i := range messages {
		id := string(rune('a' + i))
		want = append(want, id)
		_, err = queues.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: in.QueueUrl, MessageBody: aws.String(`{"orderId":"` + id + `"}`)})
		require.NoError(t, err)
	}

	var got []string
	for len(got) < messages {
		page, err := queues.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: out.QueueUrl, WaitTimeSeconds: 5, MaxNumberOfMessages: 10})
		require.NoError(t, err, "received so far: %v", got)
		for _, m := range page.Messages {
			got = append(got, *m.Body)
			_, err = queues.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: out.QueueUrl, ReceiptHandle: m.ReceiptHandle})
			require.NoError(t, err)
		}
	}
	assert.ElementsMatch(t, want, got)
	runs, err := c.ListExecutions(ctx, schemaID, fuse.ListExecutionsOptions{})
	require.NoError(t, err)
	assert.Equal(t, messages, runs.Total, "one run per message, on whichever node")
}

//go:build cloud

package cloud

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	awsRegion = "us-east-1"
	awsKey    = "test"
)

func awsEndpoint() string { return endpoint("CLOUD_TEST_AWS_ENDPOINT", "http://localhost:4566") }

func awsConfig() awssdk.Config {
	return awssdk.Config{
		Region: awsRegion, BaseEndpoint: awssdk.String(awsEndpoint()),
		Credentials: credentials.NewStaticCredentialsProvider(awsKey, awsKey, ""),
	}
}

func awsAuth() map[string]any {
	return map[string]any{"region": awsRegion, "accessKeyId": awsKey, "secretAccessKey": awsKey, "endpoint": awsEndpoint()}
}

func awsPackage() *workflow.Package { return aws.New(cloudtest.NewStore(), cloud.Options{}) }

func createQueue(t *testing.T, client *sqs.Client, name string, attributes map[string]string) (url, arn string) {
	t.Helper()
	ctx := testContext(t)
	created, err := client.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: awssdk.String(name), Attributes: attributes})
	require.NoError(t, err)
	got, err := client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: created.QueueUrl, AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	require.NoError(t, err)
	return *created.QueueUrl, got.Attributes["QueueArn"]
}

func sqsConfig(url string) queue.Config {
	return queue.Config{
		Driver: queue.DriverSQS, Queue: url, Region: awsRegion, Endpoint: awsEndpoint(), Concurrency: 1,
		Credentials: map[string]string{"accessKeyId": awsKey, "secretAccessKey": awsKey},
	}
}

// left counts the messages in a queue, waiting or in flight.
func left(t *testing.T, client *sqs.Client, url string) string {
	t.Helper()
	got, err := client.GetQueueAttributes(testContext(t), &sqs.GetQueueAttributesInput{
		QueueUrl: awssdk.String(url), AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameAll},
	})
	require.NoError(t, err)
	return got.Attributes["ApproximateNumberOfMessages"] + "+" + got.Attributes["ApproximateNumberOfMessagesNotVisible"]
}

func TestSQS_sentMessage_reachesTheTriggerAndIsDeleted(t *testing.T) {
	client := sqs.NewFromConfig(awsConfig())
	url, _ := createQueue(t, client, uniqueName("orders"), nil)
	received := consume(t, sqsConfig(url), ack)

	sent := succeed(t, awsPackage(), aws.SQSSendFunctionID, awsAuth(), map[string]any{
		"queueUrl": url, "body": map[string]any{"orderId": 9}, "attributes": map[string]any{"tenant": "acme"},
	})

	m := next(t, received)
	assert.Equal(t, sent["messageId"], m.ID)
	assert.JSONEq(t, `{"orderId":9}`, string(m.Body))
	assert.Equal(t, "acme", m.Attributes["tenant"])
	assert.Equal(t, 1, m.DeliveryCount)
	assert.WithinDuration(t, time.Now(), m.PublishedAt, time.Minute)
	assert.Eventually(t, func() bool { return left(t, client, url) == "0+0" }, waitLimit, 100*time.Millisecond, "an acknowledged message is deleted")
}

func TestSQS_failedMessage_comesBackAndThenGoesToTheDeadLetterQueue(t *testing.T) {
	client := sqs.NewFromConfig(awsConfig())
	name := uniqueName("jobs")
	deadURL, deadARN := createQueue(t, client, name+"-dead", nil)
	url, _ := createQueue(t, client, name, map[string]string{
		"RedrivePolicy": `{"deadLetterTargetArn":"` + deadARN + `","maxReceiveCount":"2"}`,
	})
	received := consume(t, sqsConfig(url), func(queue.Message) error { return errors.New("not saved") })
	dead := consume(t, sqsConfig(deadURL), ack)

	succeed(t, awsPackage(), aws.SQSSendFunctionID, awsAuth(), map[string]any{"queueUrl": url, "body": "broken"})

	assert.Equal(t, 1, next(t, received).DeliveryCount)
	assert.Equal(t, 2, next(t, received).DeliveryCount)
	assert.Equal(t, "broken", string(next(t, dead).Body))
}

func TestSQS_fifoQueue_keepsTheOrderAndDropsDuplicates(t *testing.T) {
	client := sqs.NewFromConfig(awsConfig())
	url, _ := createQueue(t, client, uniqueName("steps")+".fifo", map[string]string{"FifoQueue": "true"})
	pkg := awsPackage()
	for _, m := range []struct{ body, id string }{{"first", "1"}, {"second", "2"}, {"second", "2"}, {"third", "3"}} {
		succeed(t, pkg, aws.SQSSendFunctionID, awsAuth(), map[string]any{
			"queueUrl": url, "body": m.body, "groupId": "acme", "deduplicationId": m.id,
		})
	}

	received := consume(t, sqsConfig(url), ack)

	for _, want := range []string{"first", "second", "third"} {
		assert.Equal(t, want, string(next(t, received).Body))
	}
}

func TestSQS_delayedMessage_isNotVisibleAtOnce(t *testing.T) {
	client := sqs.NewFromConfig(awsConfig())
	url, _ := createQueue(t, client, uniqueName("later"), nil)
	received := consume(t, sqsConfig(url), ack)
	start := time.Now()

	succeed(t, awsPackage(), aws.SQSSendFunctionID, awsAuth(), map[string]any{"queueUrl": url, "body": "x", "delaySeconds": 2})

	next(t, received)
	assert.GreaterOrEqual(t, time.Since(start), 1500*time.Millisecond)
}

func TestSQS_missingQueue_failsTheNode(t *testing.T) {
	out := cloudtest.Run(t, awsPackage(), aws.SQSSendFunctionID, merge(awsAuth(), map[string]any{
		"queueUrl": awsEndpoint() + "/000000000000/" + uniqueName("missing"), "body": "x",
	}))

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "sqs send")
}

func TestSNS_publishedMessage_isDeliveredToAnSQSTrigger(t *testing.T) {
	queues, topics := sqs.NewFromConfig(awsConfig()), sns.NewFromConfig(awsConfig())
	name := uniqueName("alerts")
	rawURL, rawARN := createQueue(t, queues, name+"-raw", nil)
	wrappedURL, wrappedARN := createQueue(t, queues, name+"-wrapped", nil)
	topic, err := topics.CreateTopic(testContext(t), &sns.CreateTopicInput{Name: awssdk.String(name)})
	require.NoError(t, err)
	for arn, attributes := range map[string]map[string]string{rawARN: {"RawMessageDelivery": "true"}, wrappedARN: nil} {
		_, err = topics.Subscribe(testContext(t), &sns.SubscribeInput{
			TopicArn: topic.TopicArn, Protocol: awssdk.String("sqs"), Endpoint: awssdk.String(arn), Attributes: attributes,
		})
		require.NoError(t, err)
	}
	raw, wrapped := consume(t, sqsConfig(rawURL), ack), consume(t, sqsConfig(wrappedURL), ack)

	sent := succeed(t, awsPackage(), aws.SNSPublishFunctionID, awsAuth(), map[string]any{
		"topicArn": *topic.TopicArn, "body": map[string]any{"disk": "full"}, "subject": "Alert", "attributes": map[string]any{"level": "high"},
	})

	m := next(t, raw)
	assert.JSONEq(t, `{"disk":"full"}`, string(m.Body))
	assert.Equal(t, "high", m.Attributes["level"])
	var envelope struct{ MessageID, Subject, Message string }
	require.NoError(t, json.Unmarshal(next(t, wrapped).Body, &envelope))
	assert.Equal(t, sent["messageId"], envelope.MessageID)
	assert.Equal(t, "Alert", envelope.Subject)
	assert.JSONEq(t, `{"disk":"full"}`, envelope.Message)
}

func TestS3_objects_areWrittenListedReadAndSigned(t *testing.T) {
	bucket := uniqueName("invoices")
	client := s3.NewFromConfig(awsConfig(), func(o *s3.Options) { o.UsePathStyle = true })
	_, err := client.CreateBucket(testContext(t), &s3.CreateBucketInput{Bucket: awssdk.String(bucket)})
	require.NoError(t, err)

	checkStorage(t, storageCase{
		pkg: awsPackage(), put: aws.S3PutFunctionID, get: aws.S3GetFunctionID, list: aws.S3ListFunctionID, sign: aws.S3PresignFunctionID,
		common: merge(awsAuth(), map[string]any{"forcePathStyle": true, "bucket": bucket}),
	})
}

type storageCase struct {
	pkg                  *workflow.Package
	put, get, list, sign string
	common               map[string]any
	uploadHeaders        map[string]string
}

// checkStorage runs the same steps on every provider, because the functions have the same inputs
// and outputs on all of them. An empty sign skips the signed URLs.
func checkStorage(t *testing.T, c storageCase) {
	t.Helper()
	const key = "2026/12/nota 1ç.xml"
	succeed(t, c.pkg, c.put, c.common, map[string]any{"key": key, "content": "<nfe/>", "contentType": "application/xml"})
	succeed(t, c.pkg, c.put, c.common, map[string]any{"key": "2026/12/two.txt", "content": "2"})
	succeed(t, c.pkg, c.put, c.common, map[string]any{"key": "other/three.txt", "content": "3"})

	got := succeed(t, c.pkg, c.get, c.common, map[string]any{"key": key})
	assert.Equal(t, "<nfe/>", got["content"])
	assert.Equal(t, "application/xml", got["contentType"])

	listed := succeed(t, c.pkg, c.list, c.common, map[string]any{"prefix": "2026/"})
	assert.Equal(t, 2, listed["count"])
	assert.Equal(t, false, listed["truncated"])
	first := succeed(t, c.pkg, c.list, c.common, map[string]any{"limit": 1})
	assert.Equal(t, 1, first["count"])
	assert.Equal(t, true, first["truncated"])

	missing := cloudtest.Run(t, c.pkg, c.get, merge(c.common, map[string]any{"key": "missing"}))
	assert.Equal(t, workflow.FunctionError, missing.Status)

	if c.sign == "" {
		return
	}
	upload := succeed(t, c.pkg, c.sign, c.common, map[string]any{"key": "signed.txt", "method": http.MethodPut})
	code, body := fetch(t, http.MethodPut, upload["url"].(string), "from a browser", c.uploadHeaders)
	require.Less(t, code, http.StatusMultipleChoices, body)
	download := succeed(t, c.pkg, c.sign, c.common, map[string]any{"key": "signed.txt"})
	code, body = fetch(t, http.MethodGet, download["url"].(string), "", nil)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "from a browser", body)
}

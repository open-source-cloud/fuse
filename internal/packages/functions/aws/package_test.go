package aws_test

import (
	"crypto/md5" //nolint:gosec // SQS checksums use MD5
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func s3Auth(endpoint string) map[string]any {
	return map[string]any{
		"region": "us-east-1", "accessKeyId": "AKIDTEST", "secretAccessKey": "secret",
		"endpoint": endpoint, "forcePathStyle": true,
	}
}

func with(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestS3_PutGetListAgainstFakeS3(t *testing.T) {
	backend := s3mem.New()
	require.NoError(t, backend.CreateBucket("invoices"))
	srv := httptest.NewServer(gofakes3.New(backend).Server())
	t.Cleanup(srv.Close)
	pkg := aws.New(cloudtest.NewStore(), cloud.Options{})
	auth := s3Auth(srv.URL)

	put := cloudtest.Run(t, pkg, aws.S3PutFunctionID, with(auth, map[string]any{
		"bucket": "invoices", "key": "2026/12/nf-1.xml", "content": "<nfe/>", "contentType": "application/xml",
	}))
	require.Equal(t, workflow.FunctionSuccess, put.Status, put.Data)

	get := cloudtest.Run(t, pkg, aws.S3GetFunctionID, with(auth, map[string]any{"bucket": "invoices", "key": "2026/12/nf-1.xml"}))
	require.Equal(t, workflow.FunctionSuccess, get.Status, get.Data)
	assert.Equal(t, "<nfe/>", get.Data["content"])
	assert.Equal(t, "application/xml", get.Data["contentType"])

	list := cloudtest.Run(t, pkg, aws.S3ListFunctionID, with(auth, map[string]any{"bucket": "invoices", "prefix": "2026/"}))
	require.Equal(t, workflow.FunctionSuccess, list.Status, list.Data)
	assert.Equal(t, 1, list.Data["count"])
	obj := list.Data["objects"].([]any)[0].(map[string]any)
	assert.Equal(t, "2026/12/nf-1.xml", obj["key"])
	assert.EqualValues(t, 6, obj["size"])

	missing := cloudtest.Run(t, pkg, aws.S3GetFunctionID, with(auth, map[string]any{"bucket": "invoices", "key": "nope"}))
	assert.Equal(t, workflow.FunctionError, missing.Status)
}

func TestS3Presign_SignsOffline(t *testing.T) {
	pkg := aws.New(cloudtest.NewStore(), cloud.Options{})

	out := cloudtest.Run(t, pkg, aws.S3PresignFunctionID, with(s3Auth(""), map[string]any{
		"bucket": "invoices", "key": "a b.pdf", "method": "PUT", "expiresIn": 120,
	}))

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	u, err := url.Parse(out.Data["url"].(string))
	require.NoError(t, err)
	assert.Equal(t, "120", u.Query().Get("X-Amz-Expires"))
	assert.Contains(t, u.Query().Get("X-Amz-Credential"), "AKIDTEST")
	assert.NotEmpty(t, u.Query().Get("X-Amz-Signature"))
}

type recorded struct {
	mu     sync.Mutex
	target string
	body   []byte
	form   url.Values
}

func TestSQSSend_SendsBodyAttributesAndFIFOFields(t *testing.T) {
	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.target, rec.body = r.Header.Get("X-Amz-Target"), body
		rec.mu.Unlock()
		var in struct{ MessageBody string }
		_ = json.Unmarshal(body, &in)
		sum := md5.Sum([]byte(in.MessageBody)) //nolint:gosec // SQS checksum
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		_, _ = w.Write([]byte(`{"MessageId":"sqs-1","MD5OfMessageBody":"` + hex.EncodeToString(sum[:]) + `"}`))
	}))
	t.Cleanup(srv.Close)

	out := cloudtest.Run(t, aws.New(nil, cloud.Options{}), aws.SQSSendFunctionID, with(s3Auth(srv.URL), map[string]any{
		"queueUrl": srv.URL + "/123/orders.fifo", "body": map[string]any{"orderId": 9},
		"attributes": map[string]any{"tenant": "acme"}, "groupId": "acme",
	}))

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "sqs-1", out.Data["messageId"])
	assert.Equal(t, "AmazonSQS.SendMessage", rec.target)
	var sent map[string]any
	require.NoError(t, json.Unmarshal(rec.body, &sent))
	assert.JSONEq(t, `{"orderId":9}`, sent["MessageBody"].(string))
	assert.Equal(t, "acme", sent["MessageGroupId"])
	assert.Equal(t, "step-key", sent["MessageDeduplicationId"])
	assert.Equal(t, "acme", sent["MessageAttributes"].(map[string]any)["tenant"].(map[string]any)["StringValue"])
}

func TestSNSPublish_SendsMessage(t *testing.T) {
	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		rec.mu.Lock()
		rec.form = r.PostForm
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		_, _ = w.Write([]byte(`<PublishResponse xmlns="http://sns.amazonaws.com/doc/2010-03-31/"><PublishResult><MessageId>sns-1</MessageId></PublishResult></PublishResponse>`))
	}))
	t.Cleanup(srv.Close)

	out := cloudtest.Run(t, aws.New(nil, cloud.Options{}), aws.SNSPublishFunctionID, with(s3Auth(srv.URL), map[string]any{
		"topicArn": "arn:aws:sns:us-east-1:123:alerts", "body": "disk full", "subject": "Alert",
	}))

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "sns-1", out.Data["messageId"])
	assert.Equal(t, "Publish", rec.form.Get("Action"))
	assert.Equal(t, "disk full", rec.form.Get("Message"))
	assert.Equal(t, "Alert", rec.form.Get("Subject"))
	assert.False(t, rec.form.Has("MessageDeduplicationId"), "only FIFO topics take it")
	assert.True(t, strings.HasSuffix(rec.form.Get("TopicArn"), ":alerts"))
}

func TestAWS_RoleCredentialsNeedServerOptIn(t *testing.T) {
	pkg := aws.New(nil, cloud.Options{})

	get := cloudtest.Run(t, pkg, aws.S3GetFunctionID, map[string]any{"bucket": "b", "key": "k", "region": "us-east-1"})
	sqs := cloudtest.Run(t, pkg, aws.SQSSendFunctionID, map[string]any{"queueUrl": "https://sqs.example/q", "body": "x"})

	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), get.Data["error"])
	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), sqs.Data["error"])
}

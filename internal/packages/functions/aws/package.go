// Package aws provides S3, SQS and SNS functions on the official AWS SDK for Go v2.
// Credentials come from node inputs (map them from a credential, ADR-0031). Without them a node
// fails, unless the server sets CLOUD_ALLOW_AMBIENT_CREDENTIALS; then the SDK default chain
// applies (instance role, environment, shared config).
package aws

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the AWS package
const PackageID = "fuse/pkg/aws"

// Function ids
const (
	S3GetFunctionID      = "s3-get"
	S3PutFunctionID      = "s3-put"
	S3ListFunctionID     = "s3-list"
	S3PresignFunctionID  = "s3-presign"
	SQSSendFunctionID    = "sqs-send"
	SNSPublishFunctionID = "sns-publish"
)

var authParams = []workflow.ParameterSchema{
	cloud.Param("region", "string", "AWS region (default from the environment)", nil),
	cloud.Param("accessKeyId", "string", "Access key id. Map it from a credential; required unless the server allows ambient credentials", nil),
	cloud.Param("secretAccessKey", "string", "Secret access key. Map it from a credential", nil),
	cloud.Param("sessionToken", "string", "Session token for temporary credentials", nil),
	cloud.Param("endpoint", "string", "Custom endpoint, for S3 compatible storage (R2, MinIO) or LocalStack", nil),
}

var s3Params = append([]workflow.ParameterSchema{
	cloud.Param("forcePathStyle", "bool", "Use path style URLs (bucket in the path), needed by most S3 compatible services", false),
}, authParams...)

// New creates the AWS package. store may be nil, then only inline content works.
func New(store *files.Store, opts cloud.Options) *workflow.Package {
	fns := cloud.StorageFunctions(cloud.StorageNames{
		Get: S3GetFunctionID, Put: S3PutFunctionID, List: S3ListFunctionID, SignURL: S3PresignFunctionID, Bucket: "bucket",
	}, s3Params, cloud.Guard(opts, hasKeys, openS3), store, opts)
	fns = append(fns,
		cloud.PublishFunction(SQSSendFunctionID, cloud.Param("queueUrl", "string", "Queue URL", nil),
			append([]workflow.ParameterSchema{
				cloud.Param("groupId", "string", "Message group id (FIFO queues)", nil),
				cloud.Param("deduplicationId", "string", "Deduplication id (FIFO queues). The default is the key of the step, which is the same when it runs again", nil),
				cloud.Param("delaySeconds", "int", "Delay before the message is visible (0 to 900)", nil),
			}, authParams...), cloud.Guard(opts, hasKeys, openSQS), opts),
		cloud.PublishFunction(SNSPublishFunctionID, cloud.Param("topicArn", "string", "Topic ARN", nil),
			append([]workflow.ParameterSchema{
				cloud.Param("subject", "string", "Subject, used by e-mail subscriptions", nil),
				cloud.Param("groupId", "string", "Message group id (FIFO topics)", nil),
			}, authParams...), cloud.Guard(opts, hasKeys, openSNS), opts),
	)
	return workflow.NewPackage(PackageID, fns...)
}

// hasKeys reports whether a node carries its own access key
func hasKeys(input *workflow.FunctionInput) bool {
	return input.GetStr("accessKeyId") != "" && input.GetStr("secretAccessKey") != ""
}

func loadConfig(ctx context.Context, input *workflow.FunctionInput) (aws.Config, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if region := input.GetStr("region"); region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	if id := input.GetStr("accessKeyId"); id != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(id, input.GetStr("secretAccessKey"), input.GetStr("sessionToken"))))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, fmt.Errorf("aws config: %w", err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return cfg, nil
}

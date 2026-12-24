package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// S3Storage is object storage over the S3 API
type S3Storage struct {
	client *s3.Client
}

// S3Compatible is where and how to reach a service with an S3 API that is not AWS
type S3Compatible struct {
	Endpoint, Region             string
	AccessKeyID, SecretAccessKey string
	HTTPClient                   *http.Client
}

// OpenS3Compatible opens storage on another provider. It never uses the server's AWS identity.
func OpenS3Compatible(to S3Compatible) *S3Storage {
	return &S3Storage{client: s3.New(s3.Options{
		BaseEndpoint: aws.String(to.Endpoint), Region: to.Region, HTTPClient: to.HTTPClient,
		Credentials:  credentials.NewStaticCredentialsProvider(to.AccessKeyID, to.SecretAccessKey, ""),
		UsePathStyle: true,
		// Only AWS is sure to know the checksums the SDK adds by default.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})}
}

func openS3(ctx context.Context, input *workflow.FunctionInput) (cloud.Storage, error) {
	cfg, err := loadConfig(ctx, input)
	if err != nil {
		return nil, err
	}
	endpoint := input.GetStr("endpoint")
	pathStyle := false
	if v, ok := input.Get("forcePathStyle").(bool); ok {
		pathStyle = v
	}
	return &S3Storage{client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = pathStyle
	})}, nil
}

// Get reads an object of at most limit bytes
func (s *S3Storage) Get(ctx context.Context, bucket, key string, limit int64) ([]byte, string, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return nil, "", fmt.Errorf("s3 get %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = out.Body.Close() }()
	size := int64(-1)
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	data, err := cloud.ReadLimited(out.Body, size, limit)
	if err != nil {
		return nil, "", fmt.Errorf("s3 read %s/%s: %w", bucket, key, err)
	}
	return data, aws.ToString(out.ContentType), nil
}

// Put writes an object
func (s *S3Storage) Put(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: bytesReader(data), ContentType: aws.String(contentType),
		ContentLength: aws.Int64(int64(len(data))),
	})
	if err != nil {
		return fmt.Errorf("s3 put %s/%s: %w", bucket, key, err)
	}
	return nil
}

// List returns up to limit objects, and whether there are more
func (s *S3Storage) List(ctx context.Context, bucket, prefix string, limit int) ([]cloud.Object, bool, error) {
	in := &s3.ListObjectsV2Input{Bucket: aws.String(bucket)}
	if prefix != "" {
		in.Prefix = aws.String(prefix)
	}
	pager := s3.NewListObjectsV2Paginator(s.client, in)
	objects := make([]cloud.Object, 0)
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, false, fmt.Errorf("s3 list %s: %w", bucket, err)
		}
		for _, o := range page.Contents {
			if len(objects) == limit {
				return objects, true, nil
			}
			objects = append(objects, s3Object(o))
		}
	}
	return objects, false, nil
}

func s3Object(o types.Object) cloud.Object {
	obj := cloud.Object{Key: aws.ToString(o.Key), Size: aws.ToInt64(o.Size), ETag: aws.ToString(o.ETag)}
	if o.LastModified != nil {
		obj.Updated = *o.LastModified
	}
	return obj
}

// Delete removes an object. Deleting one that does not exist is not an error.
func (s *S3Storage) Delete(ctx context.Context, bucket, key string) error {
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
		return fmt.Errorf("s3 delete %s/%s: %w", bucket, key, err)
	}
	return nil
}

// SignURL returns a URL that allows one GET or PUT until it expires
func (s *S3Storage) SignURL(ctx context.Context, bucket, key, method string, expires time.Duration) (string, error) {
	presigner := s3.NewPresignClient(s.client, s3.WithPresignExpires(expires))
	switch method {
	case http.MethodGet:
		req, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err != nil {
			return "", fmt.Errorf("s3 presign: %w", err)
		}
		return req.URL, nil
	case http.MethodPut:
		req, err := presigner.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err != nil {
			return "", fmt.Errorf("s3 presign: %w", err)
		}
		return req.URL, nil
	}
	return "", errors.New("unsupported method")
}

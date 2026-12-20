package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type s3Storage struct {
	client *s3.Client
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
	return &s3Storage{client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = pathStyle
	})}, nil
}

func (s *s3Storage) Get(ctx context.Context, bucket, key string, limit int64) ([]byte, string, error) {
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

func (s *s3Storage) Put(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: bytesReader(data), ContentType: aws.String(contentType),
		ContentLength: aws.Int64(int64(len(data))),
	})
	if err != nil {
		return fmt.Errorf("s3 put %s/%s: %w", bucket, key, err)
	}
	return nil
}

func (s *s3Storage) List(ctx context.Context, bucket, prefix string, limit int) ([]cloud.Object, bool, error) {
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

func (s *s3Storage) SignURL(ctx context.Context, bucket, key, method string, expires time.Duration) (string, error) {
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

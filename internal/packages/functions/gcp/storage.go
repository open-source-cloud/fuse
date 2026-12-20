package gcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"cloud.google.com/go/storage"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"google.golang.org/api/iterator"
)

type gcsStorage struct {
	client *storage.Client
}

func openStorage(ctx context.Context, input *workflow.FunctionInput) (cloud.Storage, error) {
	opts := clientOptions(input)
	if os.Getenv("STORAGE_EMULATOR_HOST") != "" {
		// Emulators such as fake-gcs-server serve reads only on the JSON API.
		opts = append(opts, storage.WithJSONReads())
	}
	client, err := storage.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("storage client: %w", err)
	}
	return &gcsStorage{client: client}, nil
}

func (s *gcsStorage) Get(ctx context.Context, bucket, key string, limit int64) ([]byte, string, error) {
	defer func() { _ = s.client.Close() }()
	r, err := s.client.Bucket(bucket).Object(key).NewReader(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("storage get %s/%s: %w", bucket, key, err)
	}
	defer func() { _ = r.Close() }()
	data, err := cloud.ReadLimited(r, r.Attrs.Size, limit)
	if err != nil {
		return nil, "", fmt.Errorf("storage read %s/%s: %w", bucket, key, err)
	}
	return data, r.Attrs.ContentType, nil
}

func (s *gcsStorage) Put(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	defer func() { _ = s.client.Close() }()
	w := s.client.Bucket(bucket).Object(key).NewWriter(ctx)
	w.ContentType = contentType
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return fmt.Errorf("storage put %s/%s: %w", bucket, key, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("storage put %s/%s: %w", bucket, key, err)
	}
	return nil
}

func (s *gcsStorage) List(ctx context.Context, bucket, prefix string, limit int) ([]cloud.Object, bool, error) {
	defer func() { _ = s.client.Close() }()
	it := s.client.Bucket(bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	objects := make([]cloud.Object, 0)
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return objects, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("storage list %s: %w", bucket, err)
		}
		if len(objects) == limit {
			return objects, true, nil
		}
		objects = append(objects, cloud.Object{
			Key: attrs.Name, Size: attrs.Size, Updated: attrs.Updated, ContentType: attrs.ContentType, ETag: attrs.Etag,
		})
	}
}

func (s *gcsStorage) SignURL(_ context.Context, bucket, key, method string, expires time.Duration) (string, error) {
	defer func() { _ = s.client.Close() }()
	url, err := s.client.Bucket(bucket).SignedURL(key, &storage.SignedURLOptions{
		Method: method, Expires: time.Now().Add(expires), Scheme: storage.SigningSchemeV4,
	})
	if err != nil {
		return "", fmt.Errorf("storage signed url: %w", err)
	}
	return url, nil
}

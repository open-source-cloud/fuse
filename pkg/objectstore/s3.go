package objectstore

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// S3Config holds the configuration for an S3-compatible object store.
type S3Config struct {
	// Endpoint is the server. Empty means AWS S3 in Region, over TLS.
	Endpoint string
	Bucket   string
	Region   string
	// AccessKey and SecretKey sign the requests. Without them the AWS identity of the server does,
	// such as the role of an ECS task, an EKS service account or an EC2 instance.
	AccessKey string
	SecretKey string
	// SessionToken goes with temporary keys.
	SessionToken string
	UseSSL       bool
	// RejectHTML refuses HTML files with ErrHTMLRefused, for providers that do not allow them.
	RejectHTML bool
}

// S3ObjectStore stores objects in an S3-compatible service (AWS S3, MinIO, LocalStack).
type S3ObjectStore struct {
	client     *minio.Client
	bucket     string
	rejectHTML bool
}

// awsS3Endpoint is the address of AWS S3 in a region.
func awsS3Endpoint(region string) string {
	if strings.HasPrefix(region, "cn-") {
		return "https://s3." + region + ".amazonaws.com.cn"
	}
	return "https://s3." + region + ".amazonaws.com"
}

// normalizeS3Endpoint converts OBJECT_STORE_S3_ENDPOINT values into the host:port
// form required by minio-go. URLs with http/https schemes are accepted; paths are rejected.
func normalizeS3Endpoint(endpoint string, useSSL bool) (host string, secure bool, err error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return "", useSSL, fmt.Errorf("objectstore/s3: endpoint is required")
	}

	if !strings.Contains(endpoint, "://") {
		return endpoint, useSSL, nil
	}

	u, err := url.Parse(endpoint)
	if err != nil {
		return "", useSSL, fmt.Errorf("objectstore/s3: parse endpoint: %w", err)
	}
	if u.Host == "" {
		return "", useSSL, fmt.Errorf("objectstore/s3: endpoint %q has no host", endpoint)
	}
	if path := strings.Trim(u.Path, "/"); path != "" {
		return "", useSSL, fmt.Errorf("objectstore/s3: endpoint must not include a path (got %q)", u.Path)
	}

	switch strings.ToLower(u.Scheme) {
	case "https":
		secure = true
	case "http":
		secure = false
	default:
		return "", useSSL, fmt.Errorf("objectstore/s3: unsupported endpoint scheme %q", u.Scheme)
	}

	return u.Host, secure, nil
}

// NewS3ObjectStore creates an S3-backed object store. It ensures the bucket
// exists, creating it if necessary.
func NewS3ObjectStore(ctx context.Context, cfg S3Config) (*S3ObjectStore, error) {
	if cfg.Endpoint == "" {
		cfg.Endpoint = awsS3Endpoint(cfg.Region)
	}
	endpoint, useSSL, err := normalizeS3Endpoint(cfg.Endpoint, cfg.UseSSL)
	if err != nil {
		return nil, err
	}
	creds, err := s3Credentials(ctx, cfg)
	if err != nil {
		return nil, err
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:  creds,
		Secure: useSSL,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("objectstore/s3: create client: %w", err)
	}

	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("objectstore/s3: check bucket %q: %w", cfg.Bucket, err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region}); err != nil {
			return nil, fmt.Errorf("objectstore/s3: create bucket %q: %w", cfg.Bucket, err)
		}
	}

	return &S3ObjectStore{client: client, bucket: cfg.Bucket, rejectHTML: cfg.RejectHTML}, nil
}

// Put uploads data to the S3 bucket under the given key.
func (s *S3ObjectStore) Put(ctx context.Context, key string, data []byte) error {
	if s.rejectHTML && isHTML(key, data) {
		return fmt.Errorf("objectstore/s3: put %q: %w", key, ErrHTMLRefused)
	}
	reader := bytes.NewReader(data)
	_, err := s.client.PutObject(ctx, s.bucket, key, reader, int64(len(data)), minio.PutObjectOptions{
		ContentType: "application/json",
	})
	if err != nil {
		return fmt.Errorf("objectstore/s3: put %q: %w", key, err)
	}
	return nil
}

var errCutShort = errors.New("the data ended before it was complete")

// streamPartSize is the memory a PutStream holds. A multipart upload has up to 10,000 parts, so
// this allows objects of 156 GiB. Without it minio-go would use parts of over 500 MiB.
const streamPartSize = 16 << 20

// htmlPeekLen leaves room for blank space before the part of a file that tells its type.
const htmlPeekLen = 64 << 10

// PutStream uploads what r returns in parts. The object only appears when the last part is in.
func (s *S3ObjectStore) PutStream(ctx context.Context, key string, r io.Reader) error {
	if s.rejectHTML {
		buffered := bufio.NewReaderSize(r, htmlPeekLen)
		// An error here comes back when the upload reads.
		if start, _ := buffered.Peek(htmlPeekLen); isHTML(key, start) {
			return fmt.Errorf("objectstore/s3: put %q: %w", key, ErrHTMLRefused)
		}
		r = buffered
	}
	_, err := s.client.PutObject(ctx, s.bucket, key, wholeReader{r}, -1, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
		PartSize:    streamPartSize,
	})
	if err != nil {
		return fmt.Errorf("objectstore/s3: put %q: %w", key, err)
	}
	return nil
}

// wholeReader hides io.ErrUnexpectedEOF, which minio-go takes for the end of the last part: it
// would store a cut file as if it were complete.
type wholeReader struct{ r io.Reader }

func (w wholeReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = errCutShort
	}
	return n, err
}

// Open reads an object from the byte at offset on.
func (s *S3ObjectStore) Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	// S3 refuses a range that starts at the end of the object, which is an empty read here.
	size, err := s.Size(ctx, key)
	if err != nil {
		return nil, err
	}
	if offset >= size {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	var opts minio.GetObjectOptions
	if offset > 0 {
		if err := opts.SetRange(offset, 0); err != nil {
			return nil, fmt.Errorf("objectstore/s3: open %q: %w", key, err)
		}
	}
	obj, err := s.client.GetObject(ctx, s.bucket, key, opts)
	if err != nil {
		return nil, fmt.Errorf("objectstore/s3: open %q: %w", key, err)
	}
	return obj, nil
}

// Get retrieves data from the S3 bucket by key.
func (s *S3ObjectStore) Get(ctx context.Context, key string) ([]byte, error) {
	// One request brings the size and the content. Client.GetObject asks for them apart, and fails when
	// the object is replaced in between.
	body, info, _, err := minio.Core{Client: s.client}.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == s3NoSuchKey {
			return nil, ErrObjectNotFound
		}
		return nil, fmt.Errorf("objectstore/s3: get %q: %w", key, err)
	}
	defer func() { _ = body.Close() }()

	// Reading into a buffer of the object's size avoids the copies of a growing one.
	var data bytes.Buffer
	data.Grow(int(max(info.Size, 0)) + bytes.MinRead)
	if _, err := data.ReadFrom(body); err != nil {
		return nil, fmt.Errorf("objectstore/s3: read %q: %w", key, err)
	}
	return data.Bytes(), nil
}

// Delete removes an object from the S3 bucket by key.
func (s *S3ObjectStore) Delete(ctx context.Context, key string) error {
	err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	if err != nil {
		return fmt.Errorf("objectstore/s3: delete %q: %w", key, err)
	}
	return nil
}

// DeletePrefix lists the objects under the prefix and removes them in batches. Besides deleting,
// the access key needs permission to list the bucket.
func (s *S3ObjectStore) DeletePrefix(ctx context.Context, prefix string) error {
	if err := checkPrefix(prefix); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var listErr error
	found := make(chan minio.ObjectInfo)
	go func() {
		defer close(found)
		for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if obj.Err != nil {
				listErr = obj.Err
				return
			}
			select {
			case found <- obj:
			case <-ctx.Done():
				return
			}
		}
	}()

	var removeErr error
	for failed := range s.client.RemoveObjects(ctx, s.bucket, found, minio.RemoveObjectsOptions{}) {
		removeErr = fmt.Errorf("remove %q: %w", failed.ObjectName, failed.Err)
	}
	// The result channel closes only after found did, so listErr is set by now.
	if err := errors.Join(listErr, removeErr); err != nil {
		return fmt.Errorf("objectstore/s3: delete prefix %q: %w", prefix, err)
	}
	return nil
}

// s3NoSuchKey is the S3 error code for a missing object.
const s3NoSuchKey = "NoSuchKey"

// Size returns the object's size in bytes.
func (s *S3ObjectStore) Size(ctx context.Context, key string) (int64, error) {
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == s3NoSuchKey {
			return 0, ErrObjectNotFound
		}
		return 0, fmt.Errorf("objectstore/s3: stat %q: %w", key, err)
	}
	return info.Size, nil
}

// Exists checks whether an object exists in the S3 bucket.
func (s *S3ObjectStore) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		errResp := minio.ToErrorResponse(err)
		if errResp.Code == s3NoSuchKey {
			return false, nil
		}
		return false, fmt.Errorf("objectstore/s3: stat %q: %w", key, err)
	}
	return true, nil
}

// Folders goes through the names of the folders under prefix. The access key needs permission to
// list the bucket.
func (s *S3ObjectStore) Folders(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield("", err)
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix}) {
			if obj.Err != nil {
				yield("", fmt.Errorf("objectstore/s3: list %q: %w", prefix, obj.Err))
				return
			}
			folder, ok := strings.CutSuffix(strings.TrimPrefix(obj.Key, prefix), "/")
			if ok && !yield(folder, nil) {
				return
			}
		}
	}
}

// LastModified returns the time of the newest object under prefix.
func (s *S3ObjectStore) LastModified(ctx context.Context, prefix string) (time.Time, error) {
	if err := checkPrefix(prefix); err != nil {
		return time.Time{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var newest time.Time
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			return time.Time{}, fmt.Errorf("objectstore/s3: list %q: %w", prefix, obj.Err)
		}
		if obj.LastModified.After(newest) {
			newest = obj.LastModified
		}
	}
	if newest.IsZero() {
		return time.Time{}, ErrObjectNotFound
	}
	return newest, nil
}

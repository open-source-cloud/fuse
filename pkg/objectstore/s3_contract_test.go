package objectstore_test

import (
	"os"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/require"
)

// TestS3ObjectStore_Contract runs against a real S3-compatible server. Set FUSE_TEST_S3_ENDPOINT
// to enable it, for example the one of `make infra-up`:
//
//	FUSE_TEST_S3_ENDPOINT=http://localhost:9000 FUSE_TEST_S3_ACCESS_KEY=... FUSE_TEST_S3_SECRET_KEY=... go test ./pkg/objectstore/
func TestS3ObjectStore_Contract(t *testing.T) {
	endpoint := os.Getenv("FUSE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("FUSE_TEST_S3_ENDPOINT not set; skipping S3 integration test")
	}
	store, err := objectstore.NewS3ObjectStore(t.Context(), objectstore.S3Config{
		Endpoint: endpoint, Bucket: "fuse-objectstore-test", Region: "us-east-1",
		AccessKey: os.Getenv("FUSE_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("FUSE_TEST_S3_SECRET_KEY"),
	})
	require.NoError(t, err)
	testObjectStore(t, store)
}

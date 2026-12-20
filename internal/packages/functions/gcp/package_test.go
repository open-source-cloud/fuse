package gcp_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"

	pb "cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestStorage_PutGetListAgainstFakeGCS(t *testing.T) {
	srv, err := fakestorage.NewServerWithOptions(fakestorage.Options{Scheme: "http", Host: "127.0.0.1"})
	require.NoError(t, err)
	t.Cleanup(srv.Stop)
	srv.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: "exports"})
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL(), "http://"))
	store := cloudtest.NewStore()
	_, err = store.Put(context.Background(), "out/clientes.csv", []byte("nome\nAna\n"))
	require.NoError(t, err)
	pkg := gcp.New(store, cloud.Options{})

	put := cloudtest.Run(t, pkg, gcp.StoragePutFunctionID, map[string]any{
		"bucket": "exports", "key": "daily/clientes.csv", "file": "out/clientes.csv", "contentType": "text/csv",
	})
	require.Equal(t, workflow.FunctionSuccess, put.Status, put.Data)

	get := cloudtest.Run(t, pkg, gcp.StorageGetFunctionID, map[string]any{"bucket": "exports", "key": "daily/clientes.csv", "file": "in/c.csv"})
	require.Equal(t, workflow.FunctionSuccess, get.Status, get.Data)
	assert.Equal(t, "text/csv", get.Data["contentType"])
	data, err := store.Get(context.Background(), "in/c.csv")
	require.NoError(t, err)
	assert.Equal(t, "nome\nAna\n", string(data))

	list := cloudtest.Run(t, pkg, gcp.StorageListFunctionID, map[string]any{"bucket": "exports", "prefix": "daily/"})
	require.Equal(t, workflow.FunctionSuccess, list.Status, list.Data)
	assert.Equal(t, 1, list.Data["count"])
}

func serviceAccountJSON(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	b, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "proj", "private_key_id": "k1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "fuse@proj.iam.gserviceaccount.com", "client_id": "1",
		"token_uri": "https://oauth2.googleapis.com/token",
	})
	require.NoError(t, err)
	return string(b)
}

func TestStorageSignedURL_SignsWithServiceAccountKey(t *testing.T) {
	out := cloudtest.Run(t, gcp.New(nil, cloud.Options{}), gcp.StorageSignedURLFunctionID, map[string]any{
		"bucket": "exports", "key": "daily/c.csv", "expiresIn": 300, "serviceAccountJson": serviceAccountJSON(t),
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	u, err := url.Parse(out.Data["url"].(string))
	require.NoError(t, err)
	assert.Contains(t, []string{"299", "300"}, u.Query().Get("X-Goog-Expires"))
	assert.Contains(t, u.Query().Get("X-Goog-Credential"), "fuse@proj.iam.gserviceaccount.com")
	assert.Contains(t, u.Path, "daily/c.csv")
}

func TestPubSubPublish_AgainstPstest(t *testing.T) {
	srv := pstest.NewServer()
	t.Cleanup(func() { _ = srv.Close() })
	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = srv.GServer.CreateTopic(context.Background(), &pb.Topic{Name: "projects/proj/topics/orders"})
	require.NoError(t, err)
	t.Setenv("PUBSUB_EMULATOR_HOST", srv.Addr)

	out := cloudtest.Run(t, gcp.New(nil, cloud.Options{}), gcp.PubSubPublishFunctionID, map[string]any{
		"topic": "projects/proj/topics/orders", "body": map[string]any{"id": 3}, "attributes": map[string]any{"k": "v"},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	msgs := srv.Messages()
	require.Len(t, msgs, 1)
	assert.Equal(t, out.Data["messageId"], msgs[0].ID)
	assert.JSONEq(t, `{"id":3}`, string(msgs[0].Data))
	assert.Equal(t, "v", msgs[0].Attributes["k"])

	noProject := cloudtest.Run(t, gcp.New(nil, cloud.Options{}), gcp.PubSubPublishFunctionID, map[string]any{"topic": "orders", "body": "x"})
	assert.Equal(t, workflow.FunctionError, noProject.Status)
}

func TestGCP_ApplicationDefaultCredentialsNeedServerOptIn(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	t.Setenv("PUBSUB_EMULATOR_HOST", "")
	pkg := gcp.New(nil, cloud.Options{})

	get := cloudtest.Run(t, pkg, gcp.StorageGetFunctionID, map[string]any{"bucket": "b", "key": "k"})
	pub := cloudtest.Run(t, pkg, gcp.PubSubPublishFunctionID, map[string]any{"topic": "projects/p/topics/t", "body": "x"})

	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), get.Data["error"])
	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), pub.Data["error"])
}

//go:build cloud

package cloud

import (
	"errors"
	"strings"
	"testing"

	"cloud.google.com/go/pubsub/v2"
	pb "cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/storage"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const gcpProject = "fuse-test"

// useGCPEmulator points the Google clients at the emulator, as the variables do on a server.
func useGCPEmulator(t *testing.T) {
	t.Helper()
	url := endpoint("CLOUD_TEST_GCP_ENDPOINT", "http://localhost:4588")
	t.Setenv("STORAGE_EMULATOR_HOST", url)
	t.Setenv("PUBSUB_EMULATOR_HOST", strings.TrimPrefix(url, "http://"))
}

func TestPubSub_publishedMessage_reachesTheTriggerAndAFailedOneComesBack(t *testing.T) {
	useGCPEmulator(t)
	ctx := testContext(t)
	client, err := pubsub.NewClient(ctx, gcpProject)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	name := uniqueName("orders")
	topic := "projects/" + gcpProject + "/topics/" + name
	_, err = client.TopicAdminClient.CreateTopic(ctx, &pb.Topic{Name: topic})
	require.NoError(t, err)
	_, err = client.SubscriptionAdminClient.CreateSubscription(ctx, &pb.Subscription{
		Name: "projects/" + gcpProject + "/subscriptions/" + name, Topic: topic, AckDeadlineSeconds: 10,
	})
	require.NoError(t, err)
	failed := false
	received := consume(t, queue.Config{Driver: queue.DriverPubSub, Project: gcpProject, Subscription: name, Concurrency: 1},
		func(queue.Message) error {
			if !failed {
				failed = true
				return errors.New("not saved")
			}
			return nil
		})

	sent := succeed(t, gcp.New(nil, cloud.Options{}), gcp.PubSubPublishFunctionID, map[string]any{
		"project": gcpProject, "topic": name, "body": map[string]any{"id": 3}, "attributes": map[string]any{"tenant": "acme"},
	})

	for _, delivery := range []string{"first", "second"} {
		m := next(t, received)
		assert.Equal(t, sent["messageId"], m.ID, "%s delivery", delivery)
		assert.JSONEq(t, `{"id":3}`, string(m.Body))
		assert.Equal(t, "acme", m.Attributes["tenant"])
	}
}

func TestCloudStorage_objects_areWrittenListedAndRead(t *testing.T) {
	useGCPEmulator(t)
	bucket := uniqueName("exports")
	client, err := storage.NewClient(testContext(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Bucket(bucket).Create(testContext(t), gcpProject, nil))

	// No signed URLs: they are signed offline for storage.googleapis.com, never for an emulator.
	checkStorage(t, storageCase{
		pkg: gcp.New(cloudtest.NewStore(), cloud.Options{}),
		put: gcp.StoragePutFunctionID, get: gcp.StorageGetFunctionID, list: gcp.StorageListFunctionID,
		common: map[string]any{"bucket": bucket},
	})
}

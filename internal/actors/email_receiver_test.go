package actors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const routerTestMsg = "From: Ana <ana@example.com>\r\nTo: orders@in.example.com\r\nSubject: Pedido 42\r\nMessage-ID: <42@example.com>\r\n\r\nOi\r\n"

func newTestEmailRouter(t *testing.T, routes ...emailRoute) (*emailRouter, *[]messaging.TriggerWorkflowMessage) {
	t.Helper()
	sent := make([]messaging.TriggerWorkflowMessage, 0)
	r := newEmailRouter(newAnyGraphs(), files.New(objectstore.NewMemoryObjectStore()), idempotency.NewMemoryStore(t.Context()), time.Hour)
	r.routes = routes
	r.send = func(msg messaging.Message) error {
		trig, err := msg.TriggerWorkflowMessage()
		if err != nil {
			return err
		}
		sent = append(sent, trig)
		return nil
	}
	return r, &sent
}

func TestEmailRouter_DeliverStartsMatchingSchemas(t *testing.T) {
	r, sent := newTestEmailRouter(t,
		emailRoute{schemaID: "orders", address: "orders@in.example.com", environment: "production"},
		emailRoute{schemaID: "catch-all", address: "@in.example.com"},
		emailRoute{schemaID: "other", address: "@other.example.com"},
	)

	assert.True(t, r.Accepts("orders@in.example.com"))
	assert.False(t, r.Accepts("orders@nowhere.example.com"))

	err := r.Deliver(context.Background(), email.Inbound{
		From: "ana@example.com",
		To:   []string{"orders@in.example.com", "sales@in.example.com"},
		Raw:  []byte(routerTestMsg),
	})
	require.NoError(t, err)

	require.Len(t, *sent, 2)
	first := (*sent)[0]
	assert.Equal(t, "orders", first.SchemaID)
	assert.Equal(t, "production", first.Environment)
	assert.Equal(t, "Pedido 42", first.Input["subject"])
	envelope, ok := first.Input["envelope"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ana@example.com", envelope["from"])
	assert.Equal(t, "catch-all", (*sent)[1].SchemaID)
}

func TestEmailRouter_DeliverIsIdempotent(t *testing.T) {
	r, sent := newTestEmailRouter(t, emailRoute{schemaID: "orders", address: "orders@in.example.com"})
	msg := email.Inbound{From: "ana@example.com", To: []string{"orders@in.example.com"}, Raw: []byte(routerTestMsg)}

	require.NoError(t, r.Deliver(context.Background(), msg))
	require.NoError(t, r.Deliver(context.Background(), msg))

	assert.Len(t, *sent, 1)
}

func TestEmailRouter_SendFailureAllowsRetry(t *testing.T) {
	r, sent := newTestEmailRouter(t, emailRoute{schemaID: "orders", address: "orders@in.example.com"})
	okSend := r.send
	r.send = func(messaging.Message) error { return errors.New("supervisor down") }
	msg := email.Inbound{From: "ana@example.com", To: []string{"orders@in.example.com"}, Raw: []byte(routerTestMsg)}

	require.Error(t, r.Deliver(context.Background(), msg))

	r.send = okSend
	require.NoError(t, r.Deliver(context.Background(), msg))
	assert.Len(t, *sent, 1)
}

const routerAttachmentMsg = "From: ana@example.com\r\nTo: orders@in.example.com\r\nMessage-ID: <att@example.com>\r\n" +
	"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/plain\r\n\r\nOi\r\n" +
	"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=nota.pdf\r\n\r\nAAA\r\n" +
	"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=nota.pdf\r\n\r\nBBB\r\n" +
	"--b--\r\n"

// countingStore counts Put calls
type countingStore struct {
	objectstore.ObjectStore
	puts int
}

func (c *countingStore) Put(ctx context.Context, key string, data []byte) error {
	c.puts++
	return c.ObjectStore.Put(ctx, key, data)
}

func TestEmailRouter_DuplicateSavesNoAttachments(t *testing.T) {
	// Arrange
	store := &countingStore{ObjectStore: objectstore.NewMemoryObjectStore()}
	r, sent := newTestEmailRouter(t, emailRoute{schemaID: "orders", address: "orders@in.example.com"})
	r.files = files.New(store)
	msg := email.Inbound{From: "ana@example.com", To: []string{"orders@in.example.com"}, Raw: []byte(routerAttachmentMsg)}

	// Act
	require.NoError(t, r.Deliver(context.Background(), msg))
	first := store.puts
	require.NoError(t, r.Deliver(context.Background(), msg))
	second := store.puts

	// Assert: same file name twice gives two files, and the retry adds none
	require.Len(t, *sent, 1)
	atts := (*sent)[0].Input["attachments"].([]any)
	require.Len(t, atts, 2)
	assert.NotEqual(t, atts[0].(map[string]any)["file"], atts[1].(map[string]any)["file"])
	assert.Equal(t, 2, first)
	assert.Equal(t, first, second)
}

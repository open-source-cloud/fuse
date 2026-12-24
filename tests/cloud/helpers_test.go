//go:build cloud

package cloud

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const waitLimit = 30 * time.Second

// endpoint returns the address in the variable or the port the compose file publishes, without
// a trailing slash.
func endpoint(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return strings.TrimRight(v, "/")
	}
	return fallback
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	t.Cleanup(cancel)
	return ctx
}

// uniqueName keeps tests apart on an emulator that is still running from an earlier run.
func uniqueName(prefix string) string {
	return prefix + "-" + strings.ReplaceAll(time.Now().UTC().Format("150405.000000"), ".", "")
}

// merge returns the maps joined, the later ones winning.
func merge(all ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range all {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// succeed runs a function that must work and returns its output data.
func succeed(t *testing.T, pkg *workflow.Package, fn string, data ...map[string]any) map[string]any {
	t.Helper()
	out := cloudtest.Run(t, pkg, fn, merge(data...))
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%s: %v", fn, out.Data)
	return out.Data
}

// fetch makes a plain HTTP request, as whoever receives a signed URL would.
func fetch(t *testing.T, method, url, body string, headers map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testContext(t), method, url, strings.NewReader(body))
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

// consume runs the queue consumer in the background and returns the messages it hands over.
// handler decides whether each one is acknowledged.
func consume(t *testing.T, cfg queue.Config, handler func(queue.Message) error) <-chan queue.Message {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cfg.Logf = t.Logf
	consumer, err := queue.New(ctx, cfg)
	require.NoError(t, err)
	received := make(chan queue.Message, 100)
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := consumer.Run(ctx, func(_ context.Context, m queue.Message) error {
			received <- m
			return handler(m)
		}); err != nil {
			t.Errorf("consumer stopped: %v", err)
		}
	})
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		_ = consumer.Close()
	})
	return received
}

func next(t *testing.T, received <-chan queue.Message) queue.Message {
	t.Helper()
	select {
	case m := <-received:
		return m
	case <-time.After(waitLimit):
		require.FailNow(t, "no message arrived", "waited %s", waitLimit)
		return queue.Message{}
	}
}

func ack(queue.Message) error { return nil }

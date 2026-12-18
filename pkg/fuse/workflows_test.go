package fuse_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// newStatusSequenceEngine answers GET /v1/workflows/{id} with the given states in order,
// repeating the last one.
func newStatusSequenceEngine(t *testing.T, states ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(states) {
			i = len(states) - 1
		}
		_, _ = fmt.Fprintf(w, `{"workflowId":"wf-1","status":%q}`, states[i])
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestWaitForWorkflow_ReturnsOnTerminalState(t *testing.T) {
	// Arrange
	srv, calls := newStatusSequenceEngine(t, fuse.StateUntriggered, fuse.StateRunning, fuse.StateFinished)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.WaitForWorkflow(context.Background(), "wf-1", time.Millisecond)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, fuse.StateFinished, out.Status)
	assert.Equal(t, int32(3), calls.Load())
}

func TestWaitForWorkflow_StopsWhenContextEnds(t *testing.T) {
	// Arrange
	srv, _ := newStatusSequenceEngine(t, fuse.StateRunning)
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	// Act
	out, err := c.WaitForWorkflow(ctx, "wf-1", 5*time.Millisecond)

	// Assert
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotNil(t, out)
	assert.Equal(t, fuse.StateRunning, out.Status, "returns the last status it read")
}

func TestWaitForWorkflow_KeepsPollingWhileNotStored(t *testing.T) {
	// Arrange
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"workflow not found","code":"ENTITY_NOT_FOUND"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"workflowId":"wf-1","status":"finished"}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.WaitForWorkflow(context.Background(), "wf-1", time.Millisecond)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, fuse.StateFinished, out.Status)
	assert.Equal(t, int32(3), calls.Load())
}

func TestWaitForWorkflow_NeverStoredReportsNotFound(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusNotFound, `{"message":"workflow not found","code":"ENTITY_NOT_FOUND"}`)
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	// Act
	out, err := c.WaitForWorkflow(ctx, "wf-1", 5*time.Millisecond)

	// Assert
	assert.Nil(t, out)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, fuse.IsNotFound(err))
}

func TestWaitForWorkflow_ReturnsOtherAPIErrors(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusUnauthorized, `{"message":"missing api key"}`)
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.WaitForWorkflow(context.Background(), "wf-1", 0)

	// Assert
	assert.True(t, fuse.IsUnauthorized(err))
}

func TestWaitForWorkflow_GivesUpOnNotFoundAfterGrace(t *testing.T) {
	// Arrange
	fuse.SetNotFoundGrace(t, 20*time.Millisecond)
	srv, _ := newFakeEngine(t, http.StatusNotFound, `{"message":"workflow not found","code":"ENTITY_NOT_FOUND"}`)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.WaitForWorkflow(context.Background(), "wrong-id", time.Millisecond)

	// Assert
	assert.Nil(t, out)
	require.Error(t, err)
	assert.True(t, fuse.IsNotFound(err))
	assert.NotErrorIs(t, err, context.DeadlineExceeded)
}

func TestWaitForWorkflow_NotFoundAfterStatusIsReturned(t *testing.T) {
	// Arrange
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `{"workflowId":"wf-1","status":"running"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"workflow not found","code":"ENTITY_NOT_FOUND"}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.WaitForWorkflow(context.Background(), "wf-1", time.Millisecond)

	// Assert
	assert.True(t, fuse.IsNotFound(err))
	require.NotNil(t, out)
	assert.Equal(t, fuse.StateRunning, out.Status)
	assert.Equal(t, int32(2), calls.Load())
}

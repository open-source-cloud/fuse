package actors

import (
	"context"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowListener takes a moment to stop, as a connection in the middle of a read does.
type slowListener struct {
	reading     bool // without a lock, so that the race detector sees a Close during a read
	closedEarly bool
}

func (l *slowListener) Listen(ctx context.Context, _ chan<- postgres.WorkflowNotification) error {
	l.reading = true
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	l.reading = false
	return nil
}

func (l *slowListener) Close(context.Context) error {
	l.closedEarly = l.reading
	return nil
}

func TestPgListenerActor_ClosesTheConnectionAfterTheLastRead(t *testing.T) {
	listener := &slowListener{reading: true}
	a := &PgListenerActor{listener: listener}
	a.Process = &subwfProcess{log: &subwfLog{}}
	require.NoError(t, a.Init())

	a.Terminate(gen.TerminateReasonShutdown)

	assert.False(t, listener.closedEarly)
}

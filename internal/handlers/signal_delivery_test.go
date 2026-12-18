package handlers

import (
	"errors"
	"testing"

	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSender struct {
	err  error
	sent int
}

func (s *fakeSender) Send(_ any, _ any) error {
	if s.err != nil {
		return s.err
	}
	s.sent++
	return nil
}

type fakeSignalStore struct {
	keys     map[string]bool
	claimed  map[int64]bool
	released []int64
	nextID   int64
}

func newFakeSignalStore() *fakeSignalStore {
	return &fakeSignalStore{keys: map[string]bool{}, claimed: map[int64]bool{}}
}

func (f *fakeSignalStore) Enqueue(sig *signals.Signal) (bool, error) {
	if f.keys[sig.Key] {
		return false, nil
	}
	f.keys[sig.Key] = true
	f.nextID++
	sig.ID = f.nextID
	return true, nil
}

func (f *fakeSignalStore) Claim(id int64) (bool, error) {
	if f.claimed[id] {
		return false, nil
	}
	f.claimed[id] = true
	return true, nil
}

func (f *fakeSignalStore) ClaimPending(string, int) ([]*signals.Signal, error) { return nil, nil }

func (f *fakeSignalStore) Release(id int64) error {
	f.claimed[id] = false
	f.released = append(f.released, id)
	return nil
}

func (f *fakeSignalStore) DropForEndedWorkflows() (int, error) { return 0, nil }

func newTestSignal(t *testing.T) *signals.Signal {
	t.Helper()
	sig, err := signals.NewAsyncResult("wf-1", workflow.NewExecID(1), workflow.NewFunctionSuccessOutput(nil))
	require.NoError(t, err)
	return sig
}

func TestDeliverSignal_WithoutStoreSendsLocally(t *testing.T) {
	sender := &fakeSender{}
	outcome, err := deliverSignal(sender, nil, newTestSignal(t))
	require.NoError(t, err)
	assert.Equal(t, signalDelivered, outcome)
	assert.Equal(t, 1, sender.sent)

	_, err = deliverSignal(&fakeSender{err: errors.New("no such process")}, nil, newTestSignal(t))
	assert.Error(t, err, "without a store a failed local send is an error, as before")
}

func TestDeliverSignal_WorkflowOnThisReplicaIsDeliveredAtOnce(t *testing.T) {
	store, sender := newFakeSignalStore(), &fakeSender{}

	outcome, err := deliverSignal(sender, store, newTestSignal(t))

	require.NoError(t, err)
	assert.Equal(t, signalDelivered, outcome)
	assert.Equal(t, 1, sender.sent)
	assert.True(t, store.claimed[1], "a delivered signal stays claimed")
}

func TestDeliverSignal_WorkflowElsewhereIsQueued(t *testing.T) {
	store, sender := newFakeSignalStore(), &fakeSender{err: errors.New("no such process")}

	outcome, err := deliverSignal(sender, store, newTestSignal(t))

	require.NoError(t, err)
	assert.Equal(t, signalQueued, outcome)
	assert.Equal(t, []int64{1}, store.released, "the signal goes back to the queue for the owning replica")
}

func TestDeliverSignal_RetriedRequestIsAcceptedOnce(t *testing.T) {
	store, sender := newFakeSignalStore(), &fakeSender{}
	execID := workflow.NewExecID(1)
	retry := func() *signals.Signal {
		sig, err := signals.NewAsyncResult("wf-1", execID, workflow.NewFunctionSuccessOutput(nil))
		require.NoError(t, err)
		return sig
	}

	first, err := deliverSignal(sender, store, retry())
	require.NoError(t, err)
	second, err := deliverSignal(sender, store, retry())
	require.NoError(t, err)

	assert.Equal(t, signalDelivered, first)
	assert.Equal(t, signalDuplicate, second)
	assert.Equal(t, 1, sender.sent)
}

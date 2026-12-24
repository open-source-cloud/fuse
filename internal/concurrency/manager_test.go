package concurrency

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_AcquireFunction(t *testing.T) {
	m := NewManager()

	release := m.AcquireFunction("pkg/fn", 2)
	assert.NotNil(t, release)
	release()
}

func TestManager_TryAcquireWorkflow(t *testing.T) {
	m := NewManager()

	release1, ok := m.TryAcquireWorkflow("schema-1", "", 1)
	assert.True(t, ok)
	assert.NotNil(t, release1)

	_, ok = m.TryAcquireWorkflow("schema-1", "", 1)
	assert.False(t, ok)

	release1()

	release2, ok := m.TryAcquireWorkflow("schema-1", "", 1)
	assert.True(t, ok)
	release2()
}

func TestManager_IsolationBetweenFunctions(t *testing.T) {
	m := NewManager()

	release1 := m.AcquireFunction("fn-a", 1)
	release2 := m.AcquireFunction("fn-b", 1)

	// Both should succeed since they are different functions
	assert.NotNil(t, release1)
	assert.NotNil(t, release2)

	release1()
	release2()
}

func TestManager_TryAcquireWorkflow_LimitsEachKey(t *testing.T) {
	m := NewManager()

	releaseA, ok := m.TryAcquireWorkflow("schema-1", "customer-a", 1)
	require.True(t, ok)
	_, ok = m.TryAcquireWorkflow("schema-1", "customer-a", 1)
	assert.False(t, ok, "the same key shares the limit")
	releaseB, ok := m.TryAcquireWorkflow("schema-1", "customer-b", 1)
	require.True(t, ok, "another key has its own limit")
	releaseOther, ok := m.TryAcquireWorkflow("schema-2", "customer-a", 1)
	require.True(t, ok, "another schema has its own limit")

	releaseA()
	releaseB()
	releaseOther()
	assert.Empty(t, m.workflows, "keys without executions are forgotten")
}

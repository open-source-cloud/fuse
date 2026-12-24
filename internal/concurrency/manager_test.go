package concurrency

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestManager_AcquireFunction(t *testing.T) {
	m := NewManager()

	release := m.AcquireFunction("pkg/fn", 2)
	assert.NotNil(t, release)
	release()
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

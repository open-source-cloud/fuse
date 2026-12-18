package fuse

import (
	"testing"
	"time"
)

// SetNotFoundGrace shortens WaitForWorkflow's 404 grace for one test.
func SetNotFoundGrace(t *testing.T, d time.Duration) {
	t.Helper()
	old := notFoundGrace
	notFoundGrace = d
	t.Cleanup(func() { notFoundGrace = old })
}

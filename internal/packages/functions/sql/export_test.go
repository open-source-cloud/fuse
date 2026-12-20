package sql

import "time"

// IsReadStatement exposes isReadStatement to the tests.
var IsReadStatement = isReadStatement

// NewPoolsWithClock returns pools that read the time from now, for the idle eviction tests.
func NewPoolsWithClock(now func() time.Time) *Pools {
	p := NewPools()
	p.now = now
	return p
}

// WritesFile exposes writesFile to the tests.
var WritesFile = writesFile

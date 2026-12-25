package repositories

import (
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/spend"
)

// MemorySpendRepository is the in-memory SpendRepository. A restart forgets what was spent.
type MemorySpendRepository struct {
	mu   sync.RWMutex
	runs map[string]spend.USD
	days map[schemaDay]spend.USD
}

type schemaDay struct {
	day      time.Time
	schemaID string
}

// compile-time assertion.
var _ SpendRepository = (*MemorySpendRepository)(nil)

// NewMemorySpendRepository creates a new in-memory SpendRepository.
func NewMemorySpendRepository() *MemorySpendRepository {
	return &MemorySpendRepository{runs: make(map[string]spend.USD), days: make(map[schemaDay]spend.USD)}
}

// Add records a charge.
func (r *MemorySpendRepository) Add(c spend.Charge) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.WorkflowID != "" {
		r.runs[c.WorkflowID] += c.Cost
	}
	r.days[schemaDay{day: spend.Day(c.At), schemaID: c.SchemaID}] += c.Cost
	return nil
}

// Totals returns what was spent in the day and month of at.
func (r *MemorySpendRepository) Totals(workflowID, schemaID string, at time.Time) (spend.Totals, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	today := spend.Day(at)
	first, next := spend.Month(at)
	totals := spend.Totals{Run: r.runs[workflowID]}
	for key, cost := range r.days {
		if key.day.Before(first) || !key.day.Before(next) {
			continue
		}
		isToday, isSchema := key.day.Equal(today), key.schemaID == schemaID
		totals.Month += cost
		if isToday {
			totals.Day += cost
		}
		if isSchema {
			totals.SchemaMonth += cost
		}
		if isToday && isSchema {
			totals.SchemaDay += cost
		}
	}
	return totals, nil
}

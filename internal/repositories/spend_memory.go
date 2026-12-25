package repositories

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/spend"
)

type (
	// MemorySpendRepository is the in-memory SpendRepository. A restart forgets what was spent.
	MemorySpendRepository struct {
		mu       sync.RWMutex
		metadata func(workflowID string) (map[string]string, error)
		runs     map[string]spend.Amount
		days     map[spendKey]spend.Amount
		values   map[spendKey]spend.Amount
	}

	// spendKey is what a day's spend is added up by. name and value are only set for run metadata.
	spendKey struct {
		day                   time.Time
		schemaID, name, value string
	}
)

// compile-time assertion.
var _ SpendRepository = (*MemorySpendRepository)(nil)

// NewMemorySpendRepository creates a new in-memory SpendRepository.
func NewMemorySpendRepository() *MemorySpendRepository {
	return &MemorySpendRepository{
		metadata: func(string) (map[string]string, error) { return nil, nil },
		runs:     make(map[string]spend.Amount), days: make(map[spendKey]spend.Amount), values: make(map[spendKey]spend.Amount),
	}
}

// WithMetadataOf makes the repository add up by the metadata of the runs of workflows, as the
// databases do with their table.
func (r *MemorySpendRepository) WithMetadataOf(workflows WorkflowRepository) *MemorySpendRepository {
	r.metadata = workflows.FindRunMetadata
	return r
}

// Add records a charge.
func (r *MemorySpendRepository) Add(c spend.Charge) error {
	values, err := r.metadata(c.WorkflowID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.WorkflowID != "" {
		r.runs[c.WorkflowID] = plus(r.runs[c.WorkflowID], c)
	}
	key := spendKey{day: spend.Day(c.At), schemaID: c.SchemaID}
	r.days[key] = plus(r.days[key], c)
	for key.name, key.value = range values {
		r.values[key] = plus(r.values[key], c)
	}
	return nil
}

func plus(a spend.Amount, c spend.Charge) spend.Amount {
	a.Cost += c.Cost
	if c.Unpriced {
		a.Unpriced++
	}
	return a
}

// Totals returns what was spent in the day and month of at.
func (r *MemorySpendRepository) Totals(workflowID, schemaID string, at time.Time) (spend.Totals, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	today := spend.Day(at)
	first, next := spend.Month(at)
	totals := spend.Totals{Run: r.runs[workflowID].Cost}
	for key, amount := range r.days {
		if key.day.Before(first) || !key.day.Before(next) {
			continue
		}
		isToday, isSchema := key.day.Equal(today), key.schemaID == schemaID
		totals.Month += amount.Cost
		if isToday {
			totals.Day += amount.Cost
		}
		if isSchema {
			totals.SchemaMonth += amount.Cost
		}
		if isToday && isSchema {
			totals.SchemaDay += amount.Cost
		}
	}
	return totals, nil
}

// RunSpend returns what a run spent.
func (r *MemorySpendRepository) RunSpend(workflowID string) (spend.Amount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.runs[workflowID], nil
}

// Report adds up what was spent in a period.
func (r *MemorySpendRepository) Report(q spend.ReportQuery) (spend.Report, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	in := func(key spendKey) bool {
		return !key.day.Before(q.From) && key.day.Before(q.Until) && (q.SchemaID == "" || key.schemaID == q.SchemaID) &&
			(q.MetadataName == "" || key.name == q.MetadataName && key.value == q.MetadataValue)
	}
	source := r.days
	if q.MetadataName != "" {
		source = r.values
	}
	var report spend.Report
	for key, amount := range source {
		if in(key) {
			report.Total = sum(report.Total, amount)
		}
	}
	if q.GroupBy == spend.ByMetadata {
		source = r.values
	}
	groups := make(map[string]spend.Amount)
	for key, amount := range source {
		if !in(key) || q.GroupBy == spend.ByMetadata && key.name != q.GroupName {
			continue
		}
		name := map[spend.Grouping]string{
			spend.BySchema: key.schemaID, spend.ByDay: key.day.Format(time.DateOnly), spend.ByMetadata: key.value,
		}[q.GroupBy]
		groups[name] = sum(groups[name], amount)
	}
	for name, amount := range groups {
		report.Groups = append(report.Groups, spend.Group{Key: name, Amount: amount})
	}
	slices.SortFunc(report.Groups, func(a, b spend.Group) int {
		if q.GroupBy == spend.ByDay {
			return cmp.Compare(a.Key, b.Key)
		}
		return cmp.Or(cmp.Compare(b.Cost, a.Cost), cmp.Compare(a.Key, b.Key))
	})
	report.Cut(q.Limit)
	return report, nil
}

func sum(a, b spend.Amount) spend.Amount {
	return spend.Amount{Cost: a.Cost + b.Cost, Unpriced: a.Unpriced + b.Unpriced}
}

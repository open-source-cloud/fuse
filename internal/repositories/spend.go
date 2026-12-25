package repositories

import "github.com/open-source-cloud/fuse/internal/spend"

// SpendRepository stores what AI nodes spent, by run, by schema and day, and by day and value of
// runMetadata (ADR-0058, ADR-0100).
type SpendRepository interface {
	spend.Store
	// RunSpend returns what a run spent, zero when it spent nothing.
	RunSpend(workflowID string) (spend.Amount, error)
	// Report adds up what was spent in a period.
	Report(q spend.ReportQuery) (spend.Report, error)
}

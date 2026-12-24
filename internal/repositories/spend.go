package repositories

import "github.com/open-source-cloud/fuse/internal/spend"

// SpendRepository stores what AI nodes spent, by run and by schema and day (ADR-0058).
type SpendRepository interface {
	spend.Store
}

package repositories

// OrphanRepository tells which stored payloads still belong to something in the database, so the
// others can be deleted (ADR-0019).
type OrphanRepository interface {
	// KnownWorkflows returns those of the ids that have an execution.
	KnownWorkflows(ids []string) ([]string, error)
	// KnownAwakeables returns those of the ids that have an awakeable.
	KnownAwakeables(ids []string) ([]string, error)
}

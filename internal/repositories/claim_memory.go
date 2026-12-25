package repositories

import "time"

// MemoryClaimRepository is a no-op stub used when HA is disabled.
type MemoryClaimRepository struct{}

// NewMemoryClaimRepository creates a new no-op claim repository.
func NewMemoryClaimRepository() *MemoryClaimRepository {
	return &MemoryClaimRepository{}
}

// ClaimWorkflows is a no-op in memory mode.
func (r *MemoryClaimRepository) ClaimWorkflows(_ string, _ int) ([]ClaimedWorkflow, error) {
	return nil, nil
}

// ClaimWorkflow always succeeds in memory mode (single process; no other node can contend).
func (r *MemoryClaimRepository) ClaimWorkflow(_, _ string) (bool, error) {
	return true, nil
}

// OpenWorkflows returns none, because nothing is claimed.
func (r *MemoryClaimRepository) OpenWorkflows(_ string) ([]string, error) {
	return nil, nil
}

// ReleaseWorkflows is a no-op.
func (r *MemoryClaimRepository) ReleaseWorkflows(_ string) error {
	return nil
}

// Heartbeat is a no-op in memory mode.
func (r *MemoryClaimRepository) Heartbeat(_ string, _ string, _ int) error {
	return nil
}

// LiveNodes is a no-op in memory mode.
func (r *MemoryClaimRepository) LiveNodes(_ time.Duration) ([]NodeAddress, error) {
	return nil, nil
}

// FindStaleNodes is a no-op in memory mode.
func (r *MemoryClaimRepository) FindStaleNodes(_ time.Duration) ([]string, error) {
	return nil, nil
}

// ReassignFromStaleNodes is a no-op in memory mode.
func (r *MemoryClaimRepository) ReassignFromStaleNodes(_ []string) (int, error) {
	return 0, nil
}

// RemoveNodes is a no-op in memory mode.
func (r *MemoryClaimRepository) RemoveNodes(_ []string) error {
	return nil
}

// CanIdle always allows idling in memory mode: there is no other node and no database to poll.
func (r *MemoryClaimRepository) CanIdle(_ string) (bool, error) {
	return true, nil
}

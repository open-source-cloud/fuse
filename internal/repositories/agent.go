package repositories

import "github.com/open-source-cloud/fuse/internal/agents"

// AgentRepository stores agent sessions, runs and tool calls (ADR-0070).
type AgentRepository interface {
	agents.Store
}

// NewMemoryAgentRepository creates a new in-memory AgentRepository. The store lives in package
// agents because the ai package needs it too, and it cannot import this one.
func NewMemoryAgentRepository() AgentRepository {
	return agents.NewMemoryStore()
}

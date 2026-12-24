package repositories

import "github.com/open-source-cloud/fuse/internal/agents"

// AgentRepository stores agent sessions, runs and tool calls (ADR-0070).
type AgentRepository interface {
	agents.Store
}

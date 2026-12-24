package dtos

import "time"

// AgentMemoryDTO is one message an agent remembers.
type AgentMemoryDTO struct {
	Role string    `json:"role" enums:"user,assistant"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// AgentMemoryListResponse is what agents remember about a person or thing, newest first.
type AgentMemoryListResponse struct {
	Items []AgentMemoryDTO `json:"items"`
}

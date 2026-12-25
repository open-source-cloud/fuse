package handlers

import (
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

const (
	// AgentMemoryHandlerName is the name of the handler of agent memories.
	AgentMemoryHandlerName = "agent_memory_handler"
	// AgentMemoryHandlerPoolName is the name of its pool.
	AgentMemoryHandlerPoolName = "agent_memory_handler_pool"
	// maxListedMemories bounds how many memories one response has.
	maxListedMemories = 1_000
)

type (
	// AgentMemoryHandlerFactory is the factory for the AgentMemoryHandler.
	AgentMemoryHandlerFactory HandlerFactory[*AgentMemoryHandler]

	// AgentMemoryHandler shows and deletes what the agents of a workflow remember about a person or
	// thing (ADR-0074).
	AgentMemoryHandler struct {
		Handler
		memories           agents.MemoryKeeper
		defaultEnvironment string
	}
)

// NewAgentMemoryHandlerFactory creates a new AgentMemoryHandlerFactory.
func NewAgentMemoryHandlerFactory(repo repositories.AgentRepository, cfg *config.Config) *AgentMemoryHandlerFactory {
	return &AgentMemoryHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &AgentMemoryHandler{memories: repo, defaultEnvironment: cfg.Environment}
		},
	}
}

// HandleGet lists the memories (GET /v1/schemas/{schemaID}/memories/{memoryID})
// @Summary Show what agents remember
// @Description The latest messages the agents of a workflow remember about a person or thing, newest first, up to 1000
// @Tags agents
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param memoryID path string true "The id in the memory input of the agent"
// @Param environment query string false "Environment of the memory (defaults to FUSE_ENVIRONMENT)"
// @Success 200 {object} dtos.AgentMemoryListResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/memories/{memoryID} [get]
func (h *AgentMemoryHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	key, err := h.key(r)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	found, err := h.memories.Recall(r.Context(), key, maxListedMemories)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	items := make([]dtos.AgentMemoryDTO, 0, len(found))
	for _, m := range found {
		role := "assistant"
		if m.Author == "user" {
			role = m.Author
		}
		items = append(items, dtos.AgentMemoryDTO{Role: role, Text: m.Text, At: m.At})
	}
	return h.SendJSON(w, http.StatusOK, dtos.AgentMemoryListResponse{Items: items})
}

// HandleDelete deletes the memories (DELETE /v1/schemas/{schemaID}/memories/{memoryID})
// @Summary Delete what agents remember
// @Description Deletes everything the agents of a workflow remember about a person or thing. Conversations and executions stay
// @Tags agents
// @Param schemaID path string true "Schema ID"
// @Param memoryID path string true "The id in the memory input of the agent"
// @Param environment query string false "Environment of the memory (defaults to FUSE_ENVIRONMENT)"
// @Success 204 "No Content"
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/memories/{memoryID} [delete]
func (h *AgentMemoryHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	key, err := h.key(r)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	deleted, err := h.memories.Forget(r.Context(), key)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	h.Log().Info("deleted %d memories of the agents of schema %s", deleted, key.SchemaID)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *AgentMemoryHandler) key(r *http.Request) (agents.MemoryKey, error) {
	key := agents.MemoryKey{Environment: r.URL.Query().Get("environment")}
	if key.Environment == "" {
		key.Environment = h.defaultEnvironment
	}
	var err error
	if key.SchemaID, err = h.GetPathParam(r, "schemaID"); err != nil {
		return key, err
	}
	if key.ID, err = h.GetPathParam(r, "memoryID"); err != nil {
		return key, err
	}
	if len(key.ID) > agents.MaxMemoryID {
		return key, fmt.Errorf("memoryID is longer than %d characters", agents.MaxMemoryID)
	}
	return key, nil
}

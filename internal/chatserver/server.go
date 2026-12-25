// Package chatserver lets people and apps talk to the agents of a workflow over HTTP (ADR-0072). It
// speaks AG-UI, the protocol chat interfaces use for agents. Only a schema whose chat block enables
// it is served.
//
// One message is one workflow execution, and a conversation is the agent session that its messages
// share. The execution does not depend on the request: it goes on when the caller disconnects, and
// any replica can show how far it got.
package chatserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
	"unicode"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/events"
	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxRequestBytes caps a request. Chat clients send the whole history with every message.
	maxRequestBytes = 10 << 20
	// maxHistoryEvents bounds what one read of a conversation returns.
	maxHistoryEvents = 1_000
	idempotencyNS    = "chat:"
	// WorkflowIDHeader names the execution that answers a message.
	WorkflowIDHeader = "X-Fuse-Workflow-Id"
)

// Options are what the server needs from the engine.
type Options struct {
	// API is the engine's HTTP router, which serves the triggers.
	API       http.Handler
	Graphs    services.GraphService
	Workflows repositories.WorkflowRepository
	Agents    agents.Store
	Live      *agents.Live
	// DefaultEnvironment is where executions run when the schema names no environment.
	DefaultEnvironment string
}

type server struct{ Options }

// Register adds the routes to the router, under path.
func Register(router *mux.Router, path string, opts Options) {
	s := &server{Options: opts}
	router.HandleFunc(path+"{schemaID}", s.sendMessage).Methods(http.MethodPost)
	router.HandleFunc(path+"{schemaID}/{threadID}", s.getConversation).Methods(http.MethodGet)
	router.HandleFunc(path+"{schemaID}/{threadID}", s.deleteConversation).Methods(http.MethodDelete)
	router.HandleFunc(path+"{schemaID}/{threadID}/runs/{workflowID}", s.followRun).Methods(http.MethodGet)
}

// conversation is a conversation of a schema that serves chats.
type conversation struct {
	schema   *workflow.GraphSchema
	threadID string
	key      agents.SessionKey
}

// sendMessage gives a message to the agent and streams the answer.
// @Summary Send a message to an agent
// @Description Sends the last message of the request to the agent of a workflow and streams the answer as AG-UI events (Server-Sent Events). The schema needs a chat block with enabled true. The same runId sent again follows the same run.
// @Tags chat
// @Accept json
// @Produce text/event-stream
// @Param schemaID path string true "Schema ID"
// @Param request body object true "AG-UI RunAgentInput: threadId, runId, messages and forwardedProps"
// @Success 200 {string} string "AG-UI events"
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/chat/{schemaID} [post]
func (s *server) sendMessage(w http.ResponseWriter, r *http.Request) {
	var input types.RunAgentInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, handlers.BadRequest, "the body is not a valid AG-UI request: "+err.Error())
		return
	}
	if input.ThreadID == "" {
		input.ThreadID = events.GenerateThreadID()
	}
	if input.RunID == "" {
		input.RunID = events.GenerateRunID()
	}
	c, ok := s.open(w, mux.Vars(r)["schemaID"], input.ThreadID)
	if !ok {
		return
	}
	trigger, err := triggerInput(&input)
	if err != nil {
		writeError(w, http.StatusBadRequest, handlers.BadRequest, err.Error())
		return
	}
	// The watch starts first, so the agent finds somebody watching however fast it starts.
	watch := s.Live.Watch(c.key)
	defer watch.Close()
	id, ok := s.trigger(w, r, c, input.RunID, trigger)
	if !ok {
		return
	}
	s.stream(w, r, c, input.RunID, id, watch)
}

// followRun streams a run of the conversation that somebody else started, or that was started before.
// @Summary Follow a run of a conversation
// @Description Streams a run from its beginning, also when it runs on another replica. The ids of open runs are in the conversation.
// @Tags chat
// @Produce text/event-stream
// @Param schemaID path string true "Schema ID"
// @Param threadID path string true "Conversation ID"
// @Param workflowID path string true "Workflow ID of the run"
// @Success 200 {string} string "AG-UI events"
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/chat/{schemaID}/{threadID}/runs/{workflowID} [get]
func (s *server) followRun(w http.ResponseWriter, r *http.Request) {
	c, ok := s.open(w, mux.Vars(r)["schemaID"], mux.Vars(r)["threadID"])
	if !ok {
		return
	}
	id := mux.Vars(r)["workflowID"]
	turns, err := s.Agents.Turns(r.Context(), c.key, agents.TurnFilter{WorkflowID: pkgworkflow.ID(id)})
	if err != nil {
		internalError(w, r, err)
		return
	}
	if len(turns) == 0 {
		writeError(w, http.StatusNotFound, handlers.EntityNotFound, "run not found")
		return
	}
	watch := s.Live.Watch(c.key)
	defer watch.Close()
	s.stream(w, r, c, id, id, watch)
}

// conversationResponse is a stored conversation.
type conversationResponse struct {
	ThreadID string          `json:"threadId"`
	Messages []types.Message `json:"messages" swaggertype:"array,object"`
	// OpenRuns are the messages the agent is still working on.
	OpenRuns []openRun `json:"openRuns"`
}

type openRun struct {
	WorkflowID string    `json:"workflowId"`
	Message    string    `json:"message"`
	StartedAt  time.Time `json:"startedAt"`
}

// getConversation returns the messages of a conversation.
// @Summary Read a conversation
// @Description Returns the latest messages of a conversation and the runs that are still open.
// @Tags chat
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param threadID path string true "Conversation ID"
// @Success 200 {object} conversationResponse
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/chat/{schemaID}/{threadID} [get]
func (s *server) getConversation(w http.ResponseWriter, r *http.Request) {
	c, ok := s.open(w, mux.Vars(r)["schemaID"], mux.Vars(r)["threadID"])
	if !ok {
		return
	}
	if _, err := s.Agents.FindSession(r.Context(), c.key); err != nil {
		if errors.Is(err, agents.ErrSessionNotFound) {
			writeError(w, http.StatusNotFound, handlers.EntityNotFound, "conversation not found")
			return
		}
		internalError(w, r, err)
		return
	}
	stored, err := s.Agents.Events(r.Context(), c.key, agents.EventFilter{Last: maxHistoryEvents})
	if err != nil {
		internalError(w, r, err)
		return
	}
	turns, err := s.Agents.Turns(r.Context(), c.key, agents.TurnFilter{OpenOnly: true})
	if err != nil {
		internalError(w, r, err)
		return
	}
	response := conversationResponse{ThreadID: c.threadID, OpenRuns: make([]openRun, 0, len(turns))}
	if response.Messages, err = messages(stored, c.schema.Chat.ShowTools); err != nil {
		internalError(w, r, err)
		return
	}
	for _, t := range turns {
		response.OpenRuns = append(response.OpenRuns, openRun{WorkflowID: t.Run.WorkflowID.String(), Message: t.Message, StartedAt: t.StartedAt})
	}
	writeJSON(w, http.StatusOK, response)
}

// deleteConversation forgets a conversation. Runs that are still open go on, without adding to it.
// @Summary Delete a conversation
// @Description Deletes the messages of a conversation. Executions stay until their own retention ends.
// @Tags chat
// @Param schemaID path string true "Schema ID"
// @Param threadID path string true "Conversation ID"
// @Success 204
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/chat/{schemaID}/{threadID} [delete]
func (s *server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	c, ok := s.open(w, mux.Vars(r)["schemaID"], mux.Vars(r)["threadID"])
	if !ok {
		return
	}
	if err := s.Agents.DeleteSession(r.Context(), c.key); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// open finds the conversation of a schema. It answers the request when the schema serves no chats,
// the same way as for one that does not exist.
func (s *server) open(w http.ResponseWriter, schemaID, threadID string) (*conversation, bool) {
	graph, err := s.Graphs.FindByID(schemaID)
	if err != nil && !errors.Is(err, repositories.ErrGraphNotFound) {
		log.Error().Err(err).Msg("chat: load the schema")
		writeError(w, http.StatusInternalServerError, handlers.InternalServerError, "Internal server error")
		return nil, false
	}
	var schema workflow.GraphSchema
	if err == nil {
		schema = graph.Schema()
	}
	if schema.Chat == nil || !schema.Chat.Enabled {
		writeError(w, http.StatusNotFound, handlers.EntityNotFound, "agent not found")
		return nil, false
	}
	if len(threadID) > agents.MaxConversationID || strings.ContainsFunc(threadID, unicode.IsControl) {
		writeError(w, http.StatusBadRequest, handlers.BadRequest, fmt.Sprintf("threadId must have up to %d printable characters", agents.MaxConversationID))
		return nil, false
	}
	environment := schema.Chat.Environment
	if environment == "" {
		environment = s.DefaultEnvironment
	}
	return &conversation{schema: &schema, threadID: threadID, key: agents.ConversationKey(environment, schema.ID, threadID)}, true
}

// triggerInput turns the request into the input of the workflow, which has the same shape as for a
// message that comes over A2A. The earlier messages in the request are ignored: the engine has them,
// and a caller could write anything there in the agent's name.
func triggerInput(input *types.RunAgentInput) (map[string]any, error) {
	if len(input.Resume) > 0 {
		return nil, errors.New("resume is not supported")
	}
	if len(input.Messages) == 0 || input.Messages[len(input.Messages)-1].Role != types.RoleUser {
		return nil, errors.New("the last message must be a message of the user")
	}
	message := input.Messages[len(input.Messages)-1]
	text, err := messageText(message.Content)
	if err != nil {
		return nil, err
	}
	data := map[string]any{}
	if input.ForwardedProps != nil {
		object, ok := input.ForwardedProps.(map[string]any)
		if !ok {
			return nil, errors.New("forwardedProps must be an object")
		}
		data = object
	}
	messageID := message.ID
	if messageID == "" {
		messageID = input.RunID
	}
	return map[string]any{"message": text, "data": data, "messageId": messageID, "contextId": input.ThreadID}, nil
}

func messageText(content any) (string, error) {
	var texts []string
	switch content := content.(type) {
	case string:
		texts = append(texts, content)
	case []any:
		for _, item := range content {
			part, _ := item.(map[string]any)
			text, ok := part["text"].(string)
			if part["type"] != types.InputContentTypeText || !ok {
				return "", errors.New("only text is accepted in a message")
			}
			texts = append(texts, text)
		}
	}
	text := strings.Join(texts, "\n")
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the message is empty")
	}
	return text, nil
}

// trigger starts the execution through the engine's own API as the caller, so API key scopes and
// idempotency are the same as there. The same run sent again gives the same execution.
func (s *server) trigger(w http.ResponseWriter, r *http.Request, c *conversation, runID string, input map[string]any) (string, bool) {
	key := sha256.Sum256([]byte(c.schema.ID + "\x00" + c.threadID + "\x00" + runID))
	body, err := json.Marshal(dtos.TriggerWorkflowRequest{
		SchemaID: c.schema.ID, IdempotencyKey: idempotencyNS + hex.EncodeToString(key[:]),
		Environment: c.schema.Chat.Environment, Input: input,
	})
	if err != nil {
		internalError(w, r, err)
		return "", false
	}
	// A caller that leaves now must not cut the trigger in half.
	req, err := http.NewRequestWithContext(context.WithoutCancel(r.Context()), http.MethodPost, "/v1/workflows/trigger", bytes.NewReader(body))
	if err != nil {
		internalError(w, r, err)
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	if authorization := r.Header.Get("Authorization"); authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.API.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return "", false
	}
	var started dtos.TriggerWorkflowResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		internalError(w, r, err)
		return "", false
	}
	return started.WorkflowID, true
}

func internalError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // nobody reads the answer
	}
	log.Error().Err(err).Msg("chat: request failed")
	writeError(w, http.StatusInternalServerError, handlers.InternalServerError, "Internal server error")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, dtos.ErrorResponse{Message: message, Code: code, Fields: handlers.EmptyFields})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Package a2aserver publishes workflows as agents that other agents call over the Agent2Agent
// protocol (ADR-0063). Only a schema whose a2a block enables it is served.
//
// One A2A task is one workflow execution, and the task id is the workflow id. Nothing else is
// stored. Whatever changes something is a call into the engine's own HTTP API, made in process
// with the caller's Authorization header, so API key scopes, validation and idempotency stay
// exactly as in the REST API.
package a2aserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/rs/zerolog/log"
)

const (
	// maxRequestBytes caps a message, which is stored with the execution.
	maxRequestBytes = 10 << 20

	textMode = "text/plain"
	jsonMode = "application/json"

	versionHeader = "A2A-Version"
	bearerScheme  = "apiKey"
)

// Options are what the server needs from the engine.
type Options struct {
	// API is the engine's HTTP router. Triggers, answers and cancellations are served by it.
	API        http.Handler
	Graphs     services.GraphService
	Workflows  repositories.WorkflowRepository
	Journals   repositories.JournalRepository
	Awakeables repositories.AwakeableRepository
	// Waiting tells when an execution of this replica changed. It may be nil.
	Waiting *runwait.Hub
	// BaseURL returns the public address of the engine for a request, without a trailing slash.
	BaseURL func(*http.Request) string
	// KeysRequired tells that calls need an API key, which the agent card then says.
	KeysRequired bool
	// MaxWait is how long a message waits for the workflow to end.
	MaxWait time.Duration
}

type server struct {
	Options
	contexts *contextCache
}

// Register adds the routes of the published agents to the router, under path.
func Register(router *mux.Router, path string, opts Options) {
	s := &server{Options: opts, contexts: newContextCache()}
	router.HandleFunc(path+"{schemaID}"+a2asrv.WellKnownAgentCardPath, s.serveCard)
	router.HandleFunc(path+"{schemaID}", s.serveCalls)
}

// published returns the schema when it is published. It answers the request otherwise, the same
// way for a schema that does not exist and one that is not published.
func (s *server) published(w http.ResponseWriter, r *http.Request) (*workflow.GraphSchema, bool) {
	graph, err := s.Graphs.FindByID(mux.Vars(r)["schemaID"])
	if err != nil && !errors.Is(err, repositories.ErrGraphNotFound) {
		log.Error().Err(err).Msg("a2a: load the published schema")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	if err == nil {
		if schema := graph.Schema(); schema.A2A != nil && schema.A2A.Enabled {
			return &schema, true
		}
	}
	http.Error(w, "agent not found", http.StatusNotFound)
	return nil, false
}

func (s *server) serveCard(w http.ResponseWriter, r *http.Request) {
	schema, ok := s.published(w, r)
	if !ok {
		return
	}
	a2asrv.NewAgentCardHandler(a2av0.NewStaticAgentCardProducer(s.card(schema, r))).ServeHTTP(w, r)
}

// card describes the workflow to other agents, in the 1.0 and 0.3 formats of the protocol.
func (s *server) card(schema *workflow.GraphSchema, r *http.Request) *a2a.AgentCard {
	endpoint := s.BaseURL(r) + strings.TrimSuffix(r.URL.EscapedPath(), a2asrv.WellKnownAgentCardPath)
	legacy := a2a.NewAgentInterface(endpoint, a2a.TransportProtocolJSONRPC)
	legacy.ProtocolVersion = a2av0.Version
	card := &a2a.AgentCard{
		Name:                schema.Name,
		Description:         schema.A2A.Description,
		Version:             s.version(schema.ID),
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(endpoint, a2a.TransportProtocolJSONRPC), legacy},
		DefaultInputModes:   []string{textMode, jsonMode},
		DefaultOutputModes:  []string{textMode, jsonMode},
		Skills: []a2a.AgentSkill{{
			ID: schema.ID, Name: schema.Name, Description: schema.A2A.Description, Tags: []string{"workflow"},
		}},
	}
	if s.KeysRequired {
		card.SecuritySchemes = a2a.NamedSecuritySchemes{bearerScheme: a2a.HTTPAuthSecurityScheme{
			Scheme: "Bearer", Description: "A FUSE API key with the write scope",
		}}
		card.SecurityRequirements = a2a.SecurityRequirementsOptions{{bearerScheme: {}}}
	}
	return card
}

// version is the active version of the schema.
func (s *server) version(schemaID string) string {
	history, err := s.Graphs.GetVersionHistory(schemaID)
	if err != nil || history == nil {
		return "1"
	}
	return strconv.Itoa(history.ActiveVersion)
}

func (s *server) serveCalls(w http.ResponseWriter, r *http.Request) {
	schema, ok := s.published(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	calls := &a2asrv.InterceptedHandler{Handler: &agentHandler{server: s, schema: schema, authorization: r.Header.Get("Authorization")}}
	onPanic := a2asrv.WithTransportPanicHandler(func(v any) error {
		return internalError(fmt.Errorf("panic: %v", v))
	})
	// Clients of protocol 0.3 send no version, and use other method names.
	if version := r.Header.Get(versionHeader); version == "" || strings.HasPrefix(version, "0.") {
		a2av0.NewJSONRPCHandler(calls, onPanic).ServeHTTP(w, r)
		return
	}
	a2asrv.NewJSONRPCHandler(calls, onPanic).ServeHTTP(w, r)
}

// internalError logs what happened and tells the caller only that something did.
func internalError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	log.Error().Err(err).Msg("a2a: request failed")
	return a2a.ErrInternalError
}

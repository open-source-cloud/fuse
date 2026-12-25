package services

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// WorkflowAcceptor saves a workflow, with its input, before anybody is told that it was accepted.
// A saved workflow is started by its trigger message or, when that is lost with its node, by the
// recovery and the claim sweep of the nodes that are left (ADR-0018).
type WorkflowAcceptor interface {
	// Accept saves the workflow. An empty environment means the default one. It returns
	// repositories.ErrGraphNotFound without the schema, ErrSchemaDisabled when it is turned off and
	// repositories.ErrWorkflowExists when the id is taken; after any other error nothing was accepted,
	// and the caller may try again.
	Accept(schemaID string, id workflow.ID, input map[string]any, environment string) error
	// Accepted reports whether the workflow that holds an idempotency key was saved. It was not when
	// its node stopped between the two, and then the next request with the key accepts it.
	Accepted(id workflow.ID) bool
}

type workflowAcceptor struct {
	nodeID      string
	environment string
	retention   time.Duration
	graphs      GraphService
	workflows   repositories.WorkflowRepository
	claims      repositories.ClaimRepository
}

// NewWorkflowAcceptor creates the WorkflowAcceptor of this node.
func NewWorkflowAcceptor(cfg *config.Config, graphs GraphService, workflows repositories.WorkflowRepository, claims repositories.ClaimRepository) WorkflowAcceptor {
	return &workflowAcceptor{
		nodeID: cfg.HA.EffectiveNodeID(), environment: cfg.Environment, retention: cfg.Retention.Period,
		graphs: graphs, workflows: workflows, claims: claims,
	}
}

func (s *workflowAcceptor) Accept(schemaID string, id workflow.ID, input map[string]any, environment string) error {
	graph, err := s.graphs.FindByID(schemaID)
	if err != nil {
		return err
	}
	if graph.Disabled() != nil {
		return fmt.Errorf("schema %s: %w", schemaID, ErrSchemaDisabled)
	}
	if environment == "" {
		environment = s.environment
	}
	wf := internalworkflow.New(id, graph, environment)
	wf.Accept(input)
	if err := s.workflows.Create(wf); err != nil {
		return fmt.Errorf("save workflow %s: %w", id, err)
	}
	// Without the claim another node would take a workflow whose start is late here.
	if _, err := s.claims.ClaimWorkflow(s.nodeID, id.String()); err != nil {
		log.Warn().Err(err).Str("workflowId", id.String()).Msg("accepted workflow was not claimed; any node may start it")
	}
	return nil
}

func (s *workflowAcceptor) Accepted(id workflow.ID) bool {
	return s.workflows.Exists(id.String()) || s.mayBeDeleted(id)
}

// mayBeDeleted reports whether the workflow is old enough to have ended and been deleted since, so
// that it does not run a second time.
func (s *workflowAcceptor) mayBeDeleted(id workflow.ID) bool {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return true
	}
	return s.retention > 0 && time.Since(time.Unix(parsed.Time().UnixTime())) >= s.retention
}

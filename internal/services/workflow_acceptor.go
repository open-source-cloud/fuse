package services

import (
	"fmt"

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
	// repositories.ErrGraphNotFound without the schema and repositories.ErrWorkflowExists when the
	// id is taken; after any other error nothing was accepted, and the caller may try again.
	Accept(schemaID string, id workflow.ID, input map[string]any, environment string) error
}

type workflowAcceptor struct {
	nodeID      string
	environment string
	graphs      GraphService
	workflows   repositories.WorkflowRepository
	claims      repositories.ClaimRepository
}

// NewWorkflowAcceptor creates the WorkflowAcceptor of this node.
func NewWorkflowAcceptor(cfg *config.Config, graphs GraphService, workflows repositories.WorkflowRepository, claims repositories.ClaimRepository) WorkflowAcceptor {
	return &workflowAcceptor{
		nodeID: cfg.HA.EffectiveNodeID(), environment: cfg.Environment,
		graphs: graphs, workflows: workflows, claims: claims,
	}
}

func (s *workflowAcceptor) Accept(schemaID string, id workflow.ID, input map[string]any, environment string) error {
	graph, err := s.graphs.FindByID(schemaID)
	if err != nil {
		return err
	}
	if environment == "" {
		environment = s.environment
	}
	wf := internalworkflow.New(id, graph, environment)
	wf.Accept(input)
	if err := s.workflows.Create(wf); err != nil {
		return fmt.Errorf("save workflow %s: %w", id, err)
	}
	// Without the claim another node would take a workflow that waits here for a concurrency slot.
	if _, err := s.claims.ClaimWorkflow(s.nodeID, id.String()); err != nil {
		log.Warn().Err(err).Str("workflowId", id.String()).Msg("accepted workflow was not claimed; any node may start it")
	}
	return nil
}

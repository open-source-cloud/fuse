// Package agentworkflows keeps and follows the workflows that agents write (ADR-0112), with the same
// services that the API uses.
package agentworkflows

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// Store implements ai.WorkflowStore on the services and repositories of the engine.
type Store struct {
	graphs   services.GraphService
	schemas  services.SchemaSwitch
	runs     repositories.WorkflowRepository
	traces   repositories.TraceRepository
	journals repositories.JournalRepository
}

var _ ai.WorkflowStore = (*Store)(nil)

// NewStore creates a Store.
func NewStore(
	graphs services.GraphService,
	schemas services.SchemaSwitch,
	runs repositories.WorkflowRepository,
	traces repositories.TraceRepository,
	journals repositories.JournalRepository,
) *Store {
	return &Store{graphs: graphs, schemas: schemas, runs: runs, traces: traces, journals: journals}
}

// Check returns the problems a save or a run of the schema would have.
func (s *Store) Check(id string, schema []byte) ([]ai.WorkflowProblem, error) {
	found, err := s.graphs.ValidateSchema(id, schema)
	if err != nil {
		return nil, err
	}
	problems := make([]ai.WorkflowProblem, 0, len(found))
	for _, p := range found {
		problems = append(problems, ai.WorkflowProblem{Error: p.Severity == workflow.SeverityError, Path: p.Path, Message: p.Message})
	}
	return problems, nil
}

// Save stores a schema as the next version.
func (s *Store) Save(id string, schema []byte, comment string) error {
	parsed, err := workflow.NewGraphSchemaFromJSON(schema)
	if err != nil {
		return err
	}
	_, err = s.graphs.UpsertWithComment(id, parsed, comment)
	return err
}

// Find returns the active version of a schema, or nil.
func (s *Store) Find(id string) ([]byte, error) {
	graph, err := s.graphs.FindByID(id)
	if errors.Is(err, repositories.ErrGraphNotFound) || errors.Is(err, objectstore.ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	schema := graph.Schema()
	return json.Marshal(&schema)
}

// List returns the workflows whose ids start with prefix.
func (s *Store) List(prefix string) ([]ai.StoredWorkflow, error) {
	all, err := s.graphs.ListSchemas()
	if err != nil {
		return nil, err
	}
	var own []ai.StoredWorkflow
	for _, item := range all {
		if strings.HasPrefix(item.SchemaID, prefix) {
			own = append(own, ai.StoredWorkflow{ID: item.SchemaID, Name: item.Name})
		}
	}
	return own, nil
}

// Delete removes a workflow that no other one starts.
func (s *Store) Delete(id string) error {
	return s.schemas.Delete(id, false)
}

// Runs returns the latest runs of a workflow, newest first.
func (s *Store) Runs(id, environment string, limit int) ([]ai.WorkflowRun, error) {
	page, err := s.runs.FindExecutions(repositories.ExecutionListFilter{SchemaID: id, Environment: environment, Page: 1, Size: limit})
	if err != nil {
		return nil, err
	}
	runs := make([]ai.WorkflowRun, 0, len(page.Items))
	for _, item := range page.Items {
		runs = append(runs, ai.WorkflowRun{ID: item.WorkflowID, Status: item.State, Error: item.Error, StartedAt: item.CreatedAt})
	}
	return runs, nil
}

// Run returns a run with its steps, or nil.
func (s *Store) Run(runID string) (*ai.WorkflowRunDetails, error) {
	run, err := s.runs.Get(runID)
	if errors.Is(err, repositories.ErrWorkflowNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	details := &ai.WorkflowRunDetails{SchemaID: run.Graph().ID(), Environment: run.Environment(), Status: run.State().String()}
	entries, err := s.journals.LoadAll(runID)
	if err != nil {
		return nil, fmt.Errorf("load the journal: %w", err)
	}
	if details.Input, details.HasInput = workflow.AcceptedInput(entries); !details.HasInput {
		details.Input, details.HasInput = workflow.TriggerInput(entries)
	}
	trace, err := s.traces.FindByWorkflowID(runID)
	if errors.Is(err, repositories.ErrTraceNotFound) {
		return details, nil // it did not start yet
	}
	if err != nil {
		return nil, fmt.Errorf("load the trace: %w", err)
	}
	details.Error = text(trace.Error)
	for _, step := range trace.Steps {
		shown := ai.WorkflowStepRun{Node: step.FunctionNodeID, Status: step.Status, Error: text(step.Error), Input: step.Input}
		if step.Output != nil {
			shown.Output = step.Output.Data
		}
		details.Steps = append(details.Steps, shown)
	}
	return details, nil
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

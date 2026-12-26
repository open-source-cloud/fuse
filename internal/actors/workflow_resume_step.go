package actors

import (
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// handleSystemResume gives data to the workflows that wait for a key (ADR-0109). Its answers carry the key
// of the step, so a step that runs again after a restart does not answer another wait.
func (a *WorkflowHandler) handleSystemResume(action *workflowactions.RunFunctionAction) {
	key, err := internalworkflow.WaitKey(action.Args["key"])
	if err != nil {
		a.failStep(action, err)
		return
	}
	all, _ := action.Args["all"].(bool)
	required, _ := action.Args["required"].(bool)
	answer := services.Answer{
		Environment: a.workflow.Environment(),
		Key:         key,
		Data:        answerData(action.Args["data"]),
		All:         all,
		From:        "step:" + a.workflow.StepKey(action.FunctionExecID),
	}
	if all {
		answer.Since = a.startOf(action.FunctionExecID)
	}
	a.persistJournal() // the start of the step, if it is not stored yet
	a.markRunning()

	var answered []*internalworkflow.Awakeable
	err = a.store(func() (err error) {
		answered, err = services.NewAwakeableResolver(a.awakeableRepo, a.signalStore).Answer(a, answer)
		return err
	})
	switch {
	case a.leaves(err):
	case err != nil:
		a.failStep(action, fmt.Errorf("cannot answer the workflows that wait for the key: %w", err))
	case len(answered) == 0 && required:
		a.failStep(action, errors.New("no workflow waits for this key and accepts this data"))
	default:
		ids := make([]any, 0, len(answered))
		for _, awakeable := range answered {
			ids = append(ids, awakeable.WorkflowID.String())
		}
		a.endStep(action, workflow.NewFunctionSuccessOutput(map[string]any{
			"resumed": len(ids) > 0, "count": len(ids), "workflowIds": ids,
		}))
	}
}

// answerData makes an object of the data of an answer, which is what a wait returns.
func answerData(data any) map[string]any {
	switch data := data.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		return data
	default:
		return map[string]any{"value": data}
	}
}

// startOf returns when a step first started, or zero when the journal does not say.
func (a *WorkflowHandler) startOf(execID workflow.ExecID) time.Time {
	for _, entry := range a.workflow.Journal().Entries() {
		if entry.Type == internalworkflow.JournalStepStarted && entry.ExecID == execID.String() {
			return entry.Timestamp
		}
	}
	return time.Time{}
}

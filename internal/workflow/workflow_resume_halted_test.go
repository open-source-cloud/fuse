package workflow_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// A node can stop after it stored the result of a step and before it stored what comes next. The
// version before did that at the end of each sleep, so such journals exist.
func TestResume_goesOnAfterAStepThatEndedAndStartedNothing(t *testing.T) {
	// Arrange
	wf, slow := runToSlow(t, false)
	done := pkgwf.NewFunctionResultSuccess()
	wf.SetResultFor(slow.FunctionExecID, &done)
	wf.Journal().Append(workflow.JournalEntry{Type: workflow.JournalSleepCompleted, ThreadID: slow.ThreadID, ExecID: slow.FunctionExecID.String()})

	// Act
	resumed, first := restart(t, wf, false)
	_, second := restart(t, resumed, false)

	// Assert
	run, ok := first.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "got %T", first)
	assert.Equal(t, "fuse/pkg/debug/nil", run.FunctionID)
	assert.NotEqual(t, slow.FunctionExecID, run.FunctionExecID)
	again, ok := second.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "got %T", second)
	assert.Equal(t, run.FunctionExecID, again.FunctionExecID, "a second restart does not start another one")
}

func TestResume_endsAThreadWhoseLastStepEnded(t *testing.T) {
	// Arrange
	wf, slow := runToSlow(t, false)
	done := pkgwf.NewFunctionResultSuccess()
	wf.SetResultFor(slow.FunctionExecID, &done)
	last := wf.Next(slow.ThreadID).(*workflowactions.RunFunctionAction)
	wf.SetResultFor(last.FunctionExecID, &done)

	// Act
	resumed, action := restart(t, wf, false)

	// Assert
	assert.Equal(t, workflowactions.ActionNoop, action.Type())
	assert.True(t, resumed.AllThreadsFinished())
}

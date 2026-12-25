package workflow

import (
	"strconv"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// stepKeys gives each step a key that stays the same every time the step runs again: after an error,
// after a restart, or on another replica (ADR-0106). It is the execution id, which the journal has
// before the step starts, for all but two kinds of steps that get a new id when they run again:
//   - one inside a ForEach loop, whose iteration starts over after a restart. Its key comes from the
//     loop, the place in the list and the step;
//   - one that somebody retried by hand, which has the key of the step that failed.
type stepKeys struct {
	keys       map[string]string // by execution id, for those that differ from it
	iterations map[uint16]*iterationKeys
}

type iterationKeys struct {
	loop   string // the key of the loop step
	index  int
	visits map[string]int // how often each step ran in this iteration
}

func newStepKeys() *stepKeys {
	return &stepKeys{keys: map[string]string{}, iterations: map[uint16]*iterationKeys{}}
}

func (k *stepKeys) of(execID string) string {
	if key, ok := k.keys[execID]; ok {
		return key
	}
	return execID
}

func (k *stepKeys) startIteration(threadID uint16, loopExecID string, index int) {
	k.iterations[threadID] = &iterationKeys{loop: k.of(loopExecID), index: index, visits: map[string]int{}}
}

func (k *stepKeys) startStep(threadID uint16, nodeID, execID string) {
	iteration := k.iterations[threadID]
	if _, known := k.keys[execID]; known || iteration == nil {
		return
	}
	iteration.visits[nodeID]++
	name := strconv.Itoa(iteration.index) + "/" + strconv.Itoa(iteration.visits[nodeID]) + "/" + nodeID
	loop, err := uuid.Parse(iteration.loop)
	if err != nil {
		loop, name = uuid.Nil, iteration.loop+"/"+name
	}
	k.keys[execID] = uuid.NewSHA1(loop, []byte(name)).String()
}

func (k *stepKeys) retry(execID, previous string) {
	k.keys[execID] = k.of(previous)
}

// read follows the journal of a workflow that goes on after a restart.
func (k *stepKeys) read(entry *JournalEntry) {
	switch entry.Type {
	case JournalThreadCreated:
		delete(k.iterations, entry.ThreadID) // the thread of a finished iteration is used again
	case JournalForEachIterationStarted:
		delete(k.iterations, entry.ThreadID)
		if loop, index, ok := iterationPlace(entry); ok {
			k.startIteration(entry.ThreadID, loop, index)
		}
	case JournalStepStarted:
		k.startStep(entry.ThreadID, entry.FunctionNodeID, entry.ExecID)
	case JournalStepManualRetry:
		if previous, ok := entry.Data["previousExecId"].(string); ok {
			k.retry(entry.ExecID, previous)
		}
	}
}

// StepKey returns the key of a step, to send to a service that can tell a repeated request by it.
func (w *Workflow) StepKey(execID workflow.ExecID) string {
	return w.stepKeys.of(execID.String())
}

// iterationPlace reads which execution of a loop an iteration belongs to and its place there. Journals
// of older versions do not have it.
func iterationPlace(entry *JournalEntry) (loopExecID string, index int, ok bool) {
	loopExecID, _ = entry.Data[journalLoopExec].(string)
	switch n := entry.Data[journalLoopIndex].(type) {
	case int:
		index = n
	case float64:
		index = int(n)
	default:
		return "", 0, false
	}
	return loopExecID, index, loopExecID != ""
}

// FinishedIterations returns the results of the iterations of a loop that already ended, by their place,
// so that a loop that was cut off goes on with the others.
func (w *Workflow) FinishedIterations(loopExecID workflow.ExecID) map[int]any {
	places := map[uint16]int{}
	results := map[uint16]any{}
	finished := map[int]any{}
	for _, entry := range w.journal.Entries() {
		switch entry.Type {
		case JournalForEachIterationStarted:
			delete(places, entry.ThreadID)
			if loop, index, ok := iterationPlace(&entry); ok && loop == loopExecID.String() {
				places[entry.ThreadID] = index
			}
		case JournalStepCompleted, JournalStepFailed:
			if entry.Result != nil {
				results[entry.ThreadID] = entry.Result.Output.Data
			}
		case JournalForEachIterationCompleted:
			if index, ok := places[entry.ThreadID]; ok && entry.ExecID == loopExecID.String() {
				finished[index] = results[entry.ThreadID]
			}
		}
	}
	return finished
}

package workflow

import "time"

// approvalFunctionID is the function that waits for the answer of a person.
const approvalFunctionID = "fuse/pkg/approval/request"

// stepProgress is what the journal says about the step a thread is on.
type stepProgress struct {
	execID, nodeID string
	results        int
	failed         bool
	waiting        bool
	sleepsUntil    time.Time
}

// IsParked reports whether nothing can happen in an execution before until, unless someone outside
// acts: every step in progress waits for an event, for a person, or for a sleep that ends later. It
// reads the journal, so any replica can tell, not only the one that runs the workflow.
func IsParked(schema *GraphSchema, entries []JournalEntry, until time.Time) bool {
	if isUndoing(entries) {
		return false
	}
	functions := make(map[string]string, len(schema.Nodes))
	for _, node := range schema.Nodes {
		functions[node.ID] = node.Function
	}
	current := currentSteps(entries)
	for _, step := range current {
		answered := step.failed || step.results > 1 || (step.results == 1 && functions[step.nodeID] != approvalFunctionID)
		waits := step.waiting || step.sleepsUntil.After(until) || (step.results == 1 && functions[step.nodeID] == approvalFunctionID)
		if answered || !waits {
			return false
		}
	}
	return len(current) > 0
}

// currentSteps returns the last step of each thread that has not ended.
func currentSteps(entries []JournalEntry) map[uint16]*stepProgress {
	current := make(map[uint16]*stepProgress)
	for _, entry := range entries {
		if entry.Type == JournalStepStarted {
			current[entry.ThreadID] = &stepProgress{execID: entry.ExecID, nodeID: entry.FunctionNodeID}
			continue
		}
		step := current[entry.ThreadID]
		if step == nil {
			continue
		}
		if entry.Type == JournalThreadDone {
			delete(current, entry.ThreadID)
			continue
		}
		if entry.ExecID != step.execID {
			continue
		}
		switch entry.Type {
		case JournalStepCompleted:
			step.results++
		case JournalStepFailed:
			step.failed = true
		case JournalStepManualRetry, JournalStepRetrying:
			step.results, step.failed = 0, false
		case JournalAwakeableCreated:
			step.waiting = true
		case JournalAwakeableResolved, JournalSleepCompleted:
			step.waiting, step.sleepsUntil = false, time.Time{}
		case JournalSleepStarted:
			text, _ := entry.Data["duration"].(string)
			if duration, err := time.ParseDuration(text); err == nil {
				step.sleepsUntil = entry.Timestamp.Add(duration)
			}
		}
	}
	return current
}

package a2aserver

import (
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/store"
)

// failedText is all a caller learns about a failure: the error may hold internal details, which the
// owner of the workflow reads in its trace.
const failedText = "The workflow ended with an error."

// task shows an execution as a task.
func (h *agentHandler) task(exec *execution) *a2a.Task {
	task := &a2a.Task{
		ID:        a2a.TaskID(exec.workflow.ID().String()),
		ContextID: exec.contextID,
		Status:    a2a.TaskStatus{State: taskState(exec.workflow.State())},
	}
	switch {
	case exec.question != nil:
		task.Status.State = a2a.TaskStateInputRequired
		task.Status.Message = a2a.NewMessageForTask(a2a.MessageRoleAgent, task, a2a.NewTextPart(exec.question.prompt))
	case task.Status.State == a2a.TaskStateFailed:
		task.Status.Message = a2a.NewMessageForTask(a2a.MessageRoleAgent, task, a2a.NewTextPart(failedText))
	case task.Status.State == a2a.TaskStateCompleted:
		task.Artifacts = h.artifacts(exec.workflow.AggregatedOutputSnapshot())
	}
	return task
}

// taskState maps the state of an execution. A sleeping one waits for a timer, an approval or
// another workflow, which is work in progress to the caller.
func taskState(state workflow.State) a2a.TaskState {
	switch state {
	case workflow.StateUntriggered:
		return a2a.TaskStateSubmitted
	case workflow.StateFinished:
		return a2a.TaskStateCompleted
	case workflow.StateError:
		return a2a.TaskStateFailed
	case workflow.StateCancelled:
		return a2a.TaskStateCanceled
	default:
		return a2a.TaskStateWorking
	}
}

// artifacts returns what the schema gives to the caller: the value it names, or the output of the
// nodes with nothing after them.
func (h *agentHandler) artifacts(outputs map[string]any) []*a2a.Artifact {
	path := h.schema.A2A.Output
	if path == "" && h.schema.Output != nil {
		path = h.schema.Output.Value
	}
	if path != "" {
		values := store.New()
		for node, output := range outputs {
			values.Set(node, output)
		}
		if value := values.Get(path); value != nil {
			return []*a2a.Artifact{artifact(path, value)}
		}
		return nil
	}
	hasNext := make(map[string]bool, len(h.schema.Edges))
	for _, edge := range h.schema.Edges {
		if !edge.OnError {
			hasNext[edge.From] = true
		}
	}
	var result []*a2a.Artifact
	for _, node := range h.schema.Nodes {
		if output, ran := outputs[node.ID]; ran && output != nil && !hasNext[node.ID] {
			result = append(result, artifact(node.ID, output))
		}
	}
	return result
}

// artifact holds text as text and anything else as data. Its id is fixed, so reading a task twice
// gives the same artifact.
func artifact(name string, value any) *a2a.Artifact {
	part := a2a.NewDataPart(value)
	if text, isText := value.(string); isText {
		part = a2a.NewTextPart(text)
	}
	return &a2a.Artifact{ID: a2a.ArtifactID(name), Name: name, Parts: a2a.ContentParts{part}}
}

// maxContexts bounds the memory of contextCache.
const maxContexts = 10_000

// contextCache remembers the context of recent tasks. A caller reads a running task again and again,
// and finding the context means reading the journal.
type contextCache struct {
	mu  sync.Mutex
	ids map[string]string
}

func newContextCache() *contextCache { return &contextCache{ids: map[string]string{}} }

func (c *contextCache) get(taskID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[taskID]
}

func (c *contextCache) set(taskID, contextID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ids) >= maxContexts {
		c.ids = map[string]string{}
	}
	c.ids[taskID] = contextID
}

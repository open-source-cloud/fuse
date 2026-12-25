// Package signals carries messages for a workflow across replicas through the database, so
// a signal reaches the workflow whichever replica received the HTTP request (#103).
package signals

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Kind is the kind of message a signal carries.
type Kind string

const (
	// KindAsyncResult carries the result of an async function execution.
	KindAsyncResult Kind = "async_result"
	// KindAwakeableResolved carries the data an awakeable was resolved with.
	KindAwakeableResolved Kind = "awakeable_resolved"
	// KindCancel asks for the workflow to be cancelled.
	KindCancel Kind = "cancel"
	// KindSubWorkflowCompleted tells a parent workflow how its child ended.
	KindSubWorkflowCompleted Kind = "subworkflow_completed"
)

// Signal is a durable message for one workflow. Key identifies it: the same key is stored
// and delivered once, so a retried HTTP request does not advance the workflow twice.
type Signal struct {
	ID         int64
	Key        string
	WorkflowID workflow.ID
	Kind       Kind
	Payload    json.RawMessage
}

type asyncResultPayload struct {
	ExecID workflow.ExecID         `json:"execId"`
	Output workflow.FunctionOutput `json:"output"`
	// Retry is the try of the step the result is for. It is nil when the sender does not know.
	Retry *int `json:"retry,omitempty"`
}

type awakeablePayload struct {
	AwakeableID string          `json:"awakeableId"`
	ExecID      workflow.ExecID `json:"execId"`
	ThreadID    uint16          `json:"threadId"`
	Data        map[string]any  `json:"data"`
}

type cancelPayload struct {
	Reason   string `json:"reason"`
	SkipUndo bool   `json:"skipUndo,omitempty"`
}

type subWorkflowPayload struct {
	ExecID          workflow.ExecID `json:"execId"`
	ThreadID        uint16          `json:"threadId"`
	ChildWorkflowID workflow.ID     `json:"childWorkflowId"`
	State           string          `json:"state"`
	Output          map[string]any  `json:"output"`
}

// NewAsyncResult builds the signal for an async function result. One result per execution.
func NewAsyncResult(workflowID workflow.ID, execID workflow.ExecID, output workflow.FunctionOutput) (*Signal, error) {
	return newSignal(fmt.Sprintf("async:%s:%s", workflowID, execID), workflowID, KindAsyncResult,
		asyncResultPayload{ExecID: execID, Output: output})
}

// WorkerResultKey is the key of the signal with the result of a worker task. One result per task.
func WorkerResultKey(taskID int64) string { return fmt.Sprintf("task:%d", taskID) }

// NewWorkerResult builds the signal for the result of a worker task (ADR-0097).
func NewWorkerResult(task *workertask.Task, output workflow.FunctionOutput) (*Signal, error) {
	return newSignal(WorkerResultKey(task.ID), task.WorkflowID, KindAsyncResult,
		asyncResultPayload{ExecID: task.ExecID, Output: output, Retry: &task.Retry})
}

// NewAwakeableResolved builds the signal for a resolved awakeable. One resolution per awakeable.
func NewAwakeableResolved(workflowID workflow.ID, awakeableID string, execID workflow.ExecID, threadID uint16, data map[string]any) (*Signal, error) {
	return newSignal("awakeable:"+awakeableID, workflowID, KindAwakeableResolved,
		awakeablePayload{AwakeableID: awakeableID, ExecID: execID, ThreadID: threadID, Data: data})
}

// NewCancel builds the signal that cancels a workflow. Each request is its own signal: a workflow
// that ended and was retried can be cancelled again.
func NewCancel(msg messaging.CancelWorkflowMessage) (*Signal, error) {
	return newSignal(fmt.Sprintf("cancel:%s:%s", msg.WorkflowID, uuid.NewString()), msg.WorkflowID, KindCancel,
		cancelPayload{Reason: msg.Reason, SkipUndo: msg.SkipUndo})
}

// NewSubWorkflowCompleted builds the signal for a child that ended. A child reports once.
func NewSubWorkflowCompleted(msg messaging.SubWorkflowCompletedMessage) (*Signal, error) {
	return newSignal("subworkflow:"+msg.ChildWorkflowID.String(), msg.ParentWorkflowID, KindSubWorkflowCompleted,
		subWorkflowPayload{
			ExecID: msg.ParentExecID, ThreadID: msg.ParentThreadID,
			ChildWorkflowID: msg.ChildWorkflowID, State: msg.ChildFinalState, Output: msg.ChildOutput,
		})
}

func newSignal(key string, workflowID workflow.ID, kind Kind, payload any) (*Signal, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("signals: marshal %s payload: %w", kind, err)
	}
	return &Signal{Key: key, WorkflowID: workflowID, Kind: kind, Payload: raw}, nil
}

// Message rebuilds the actor message the workflow handler expects.
func (s *Signal) Message() (messaging.Message, error) {
	switch s.Kind {
	case KindAsyncResult:
		var p asyncResultPayload
		if err := json.Unmarshal(s.Payload, &p); err != nil {
			return messaging.Message{}, fmt.Errorf("signals: decode %s: %w", s.Kind, err)
		}
		msg := messaging.NewAsyncFunctionResultMessage(s.WorkflowID, p.ExecID, p.Output)
		if p.Retry != nil {
			msg = messaging.NewWorkerResultMessage(s.WorkflowID, p.ExecID, *p.Retry, p.Output)
		}
		return msg, nil
	case KindAwakeableResolved:
		var p awakeablePayload
		if err := json.Unmarshal(s.Payload, &p); err != nil {
			return messaging.Message{}, fmt.Errorf("signals: decode %s: %w", s.Kind, err)
		}
		return messaging.NewAwakeableResolvedMessage(s.WorkflowID, p.AwakeableID, p.ExecID, p.ThreadID, p.Data), nil
	case KindCancel:
		var p cancelPayload
		if err := json.Unmarshal(s.Payload, &p); err != nil {
			return messaging.Message{}, fmt.Errorf("signals: decode %s: %w", s.Kind, err)
		}
		if p.SkipUndo {
			return messaging.NewCancelWithoutUndoMessage(s.WorkflowID, p.Reason), nil
		}
		return messaging.NewCancelWorkflowMessage(s.WorkflowID, p.Reason), nil
	case KindSubWorkflowCompleted:
		var p subWorkflowPayload
		if err := json.Unmarshal(s.Payload, &p); err != nil {
			return messaging.Message{}, fmt.Errorf("signals: decode %s: %w", s.Kind, err)
		}
		return messaging.NewSubWorkflowCompletedMessage(
			s.WorkflowID, p.ThreadID, p.ExecID, p.ChildWorkflowID, p.State, p.Output), nil
	default:
		return messaging.Message{}, fmt.Errorf("signals: unknown kind %q", s.Kind)
	}
}

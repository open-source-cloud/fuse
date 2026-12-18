// Package signals carries messages for a workflow across replicas through the database, so
// a signal reaches the workflow whichever replica received the HTTP request (#103).
package signals

import (
	"encoding/json"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Kind is the kind of message a signal carries.
type Kind string

const (
	// KindAsyncResult carries the result of an async function execution.
	KindAsyncResult Kind = "async_result"
	// KindAwakeableResolved carries the data an awakeable was resolved with.
	KindAwakeableResolved Kind = "awakeable_resolved"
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
}

type awakeablePayload struct {
	AwakeableID string          `json:"awakeableId"`
	ExecID      workflow.ExecID `json:"execId"`
	ThreadID    uint16          `json:"threadId"`
	Data        map[string]any  `json:"data"`
}

// NewAsyncResult builds the signal for an async function result. One result per execution.
func NewAsyncResult(workflowID workflow.ID, execID workflow.ExecID, output workflow.FunctionOutput) (*Signal, error) {
	return newSignal(fmt.Sprintf("async:%s:%s", workflowID, execID), workflowID, KindAsyncResult,
		asyncResultPayload{ExecID: execID, Output: output})
}

// NewAwakeableResolved builds the signal for a resolved awakeable. One resolution per awakeable.
func NewAwakeableResolved(workflowID workflow.ID, awakeableID string, execID workflow.ExecID, threadID uint16, data map[string]any) (*Signal, error) {
	return newSignal("awakeable:"+awakeableID, workflowID, KindAwakeableResolved,
		awakeablePayload{AwakeableID: awakeableID, ExecID: execID, ThreadID: threadID, Data: data})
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
		return messaging.NewAsyncFunctionResultMessage(s.WorkflowID, p.ExecID, p.Output), nil
	case KindAwakeableResolved:
		var p awakeablePayload
		if err := json.Unmarshal(s.Payload, &p); err != nil {
			return messaging.Message{}, fmt.Errorf("signals: decode %s: %w", s.Kind, err)
		}
		return messaging.NewAwakeableResolvedMessage(s.WorkflowID, p.AwakeableID, p.ExecID, p.ThreadID, p.Data), nil
	default:
		return messaging.Message{}, fmt.Errorf("signals: unknown kind %q", s.Kind)
	}
}

package chatserver

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/types"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
)

// turnContent is what a chat shows of one stored event.
type turnContent struct {
	fromModel bool
	text      string
	calls     []toolCall
	results   []toolResult
}

type toolCall struct{ id, name, arguments string }

type toolResult struct{ id, result string }

// decodeTurn reads a stored event. It returns nil for one without content. The reasoning of the
// model is left out.
func decodeTurn(e agents.Event) (*turnContent, error) {
	var event session.Event
	if err := json.Unmarshal(e.Payload, &event); err != nil {
		return nil, fmt.Errorf("decode event %s: %w", e.ID, err)
	}
	if event.Content == nil {
		return nil, nil
	}
	turn := &turnContent{fromModel: event.Content.Role == genai.RoleModel}
	var text strings.Builder
	for _, p := range event.Content.Parts {
		switch {
		case p == nil || p.Thought:
		case p.FunctionCall != nil:
			turn.calls = append(turn.calls, toolCall{id: p.FunctionCall.ID, name: p.FunctionCall.Name, arguments: object(p.FunctionCall.Args)})
		case p.FunctionResponse != nil:
			turn.results = append(turn.results, toolResult{id: p.FunctionResponse.ID, result: object(p.FunctionResponse.Response)})
		default:
			text.WriteString(p.Text)
		}
	}
	turn.text = text.String()
	return turn, nil
}

func object(v map[string]any) string {
	if v == nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}" // it was read from JSON
	}
	return string(b)
}

// messages turns the stored events of a conversation into messages.
func messages(stored []agents.Event, showTools bool) ([]types.Message, error) {
	found := make([]types.Message, 0, len(stored))
	calls := make(map[string]string) // id of a call in its run -> its id in the answer
	for _, e := range stored {
		turn, err := decodeTurn(e)
		if err != nil {
			return nil, err
		}
		if turn == nil {
			continue
		}
		if !turn.fromModel {
			if turn.text != "" {
				found = append(found, types.Message{ID: e.ID, Role: types.RoleUser, Content: turn.text})
			}
			for i, r := range turn.results {
				if showTools {
					found = append(found, types.Message{ID: fmt.Sprintf("%s-%d", e.ID, i+1), Role: types.RoleTool, ToolCallID: calls[r.id], Content: r.result})
				}
			}
			continue
		}
		message := types.Message{ID: e.ID, Role: types.RoleAssistant}
		if turn.text != "" {
			message.Content = turn.text
		}
		if showTools {
			for i, call := range turn.calls {
				calls[call.id] = fmt.Sprintf("%s-%d", e.ID, i+1)
				message.ToolCalls = append(message.ToolCalls, types.ToolCall{
					ID: calls[call.id], Type: types.ToolCallTypeFunction,
					Function: types.FunctionCall{Name: call.name, Arguments: call.arguments},
				})
			}
		}
		if message.Content != nil || len(message.ToolCalls) > 0 {
			found = append(found, message)
		}
	}
	return found, nil
}

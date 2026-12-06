package ai

import (
	"encoding/json"
	"errors"
	"strings"
)

const draftNamespace = "draft"

func (p HTTPProvider) encodeResponses(params map[string]any, history []Message) {
	input := make([]any, 0, len(history))
	for _, m := range history {
		switch {
		case m.Role == "tool":
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
		case len(m.responses) > 0:
			for _, item := range m.responses {
				input = append(input, item)
			}
		default:
			role := m.Role
			if role == "system" {
				role = "developer"
			}
			if len(m.Calls) == 0 || m.Content != "" {
				input = append(input, map[string]any{"role": role, "content": m.Content})
			}
			for _, call := range m.Calls {
				item := map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Input)}
				if p.chatGPTPlan {
					item["namespace"] = draftNamespace
				}
				input = append(input, item)
			}
		}
	}
	tools := make([]map[string]any, 0, len(draftTools))
	for _, def := range draftTools {
		tools = append(tools, map[string]any{"type": "function", "name": def.Name, "description": def.Description, "parameters": def.InputSchema, "strict": false})
	}
	if p.chatGPTPlan {
		params["tools"] = []map[string]any{{"type": "namespace", "name": draftNamespace, "description": "Read and edit the authorized Cave webpage draft.", "tools": tools}}
		params["reasoning"] = map[string]string{"effort": "low"}
	} else {
		params["tools"] = tools
		params["max_output_tokens"] = p.MaxTokens
		params["reasoning"] = map[string]string{"effort": "none"}
	}
	params["input"] = input
	params["store"] = false
}

type responsesEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Response struct {
		Status string            `json:"status"`
		Output []json.RawMessage `json:"output"`
		Usage  struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"response"`
}

// Use the ordered terminal output for tool calls and reasoning replay, not
// partial argument deltas. Only text/refusal deltas are rendered live.
func streamResponses(sse *sseReader, s *streamState, plan bool) (Turn, error) {
	for {
		kind, data, err := sse.next(s.ctx)
		if err != nil {
			return Turn{}, err
		}
		var e responsesEvent
		if err := readEvent(data, &e); err != nil || e.Type == "" || (kind != "" && kind != "message" && kind != e.Type) {
			return Turn{}, errors.New("invalid Responses stream event")
		}
		switch e.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if err := s.emit(e.Delta); err != nil {
				return Turn{}, err
			}
		case "response.completed":
			return finishResponses(s, e, plan)
		case "response.failed", "response.incomplete", "response.cancelled", "error":
			return Turn{Usage: normalizedUsage(e.Response.Usage.Input, e.Response.Usage.Output, "")}, errors.New("Responses request did not complete")
		}
	}
}

func finishResponses(s *streamState, e responsesEvent, plan bool) (Turn, error) {
	failed := Turn{Usage: normalizedUsage(e.Response.Usage.Input, e.Response.Usage.Output, "")}
	invalid := errors.New("invalid Responses terminal output")
	if e.Response.Status != "completed" || len(e.Response.Output) == 0 {
		return failed, invalid
	}
	var calls []ToolCall
	var replay []json.RawMessage
	var text strings.Builder
	refused := false
	for _, raw := range e.Response.Output {
		var item struct {
			Type, Status, Role, Name, Namespace, Arguments string
			CallID                                         string `json:"call_id"`
			Encrypted                                      string `json:"encrypted_content"`
			Content                                        []struct{ Type, Text, Refusal string }
		}
		if !validJSONObject(raw) || json.Unmarshal(raw, &item) != nil {
			return failed, invalid
		}
		switch item.Type {
		case "reasoning":
			if item.Encrypted == "" {
				continue // An unencrypted reference cannot be replayed with store:false.
			}
		case "message":
			if item.Role != "assistant" || item.Status != "completed" {
				return failed, invalid
			}
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					text.WriteString(part.Text)
				case "refusal":
					refused = true
					text.WriteString(part.Refusal)
				default:
					return failed, invalid
				}
			}
		case "function_call":
			// Call status is optional, but an explicit nonterminal status is invalid.
			if (item.Status != "" && item.Status != "completed") || (!plan && item.Namespace != "") || (plan && item.Namespace != draftNamespace) {
				return failed, invalid
			}
			calls = append(calls, ToolCall{ID: item.CallID, Name: item.Name, Input: json.RawMessage(item.Arguments)})
		default:
			return failed, invalid
		}
		replay = append(replay, raw)
	}
	if s.text.Len() == 0 {
		if err := s.emit(text.String()); err != nil {
			return failed, err
		}
	} else if s.text.String() != text.String() {
		return failed, invalid
	}
	if len(calls) == 0 && text.Len() == 0 {
		return failed, invalid
	}
	turn, err := s.finish(failed.Usage, calls, !refused, len(calls) == 0)
	if err == nil && len(calls) != 0 {
		turn.responses = replay
	}
	return turn, err
}

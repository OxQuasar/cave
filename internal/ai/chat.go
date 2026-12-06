package ai

import (
	"encoding/json"
	"errors"
	"strings"
)

func encodeChat(params map[string]any, history []Message, protocol, upstream string) {
	messages := make([]map[string]any, 0, len(history))
	for _, msg := range history {
		role := msg.Role
		if protocol == "openai" && role == "system" {
			role = "developer"
		}
		out := map[string]any{"role": role, "content": msg.Content}
		if len(msg.Calls) != 0 {
			calls := make([]map[string]any, 0, len(msg.Calls))
			for _, call := range msg.Calls {
				calls = append(calls, map[string]any{
					"id": call.ID, "type": "function",
					"function": map[string]string{"name": call.Name, "arguments": string(call.Input)},
				})
			}
			if msg.Content == "" {
				out["content"] = nil
			}
			out["tool_calls"] = calls
		}
		if msg.ToolCallID != "" {
			out["tool_call_id"] = msg.ToolCallID
		}
		messages = append(messages, out)
	}
	tools := make([]map[string]any, 0, len(draftTools))
	for _, def := range draftTools {
		tools = append(tools, map[string]any{
			"type":     "function",
			"function": map[string]any{"name": def.Name, "description": def.Description, "parameters": def.InputSchema},
		})
	}
	params["messages"] = messages
	params["tools"] = tools
	switch protocol {
	case "openrouter":
		// Usage (including actual cost where available) arrives automatically;
		// usage.include and stream_options.include_usage are deprecated here.
		params["reasoning"] = map[string]bool{"enabled": false}
		routing := map[string]any{"allow_fallbacks": false, "require_parameters": true}
		if upstream != "" {
			routing["only"] = []string{upstream}
		}
		params["provider"] = routing
	case "chat":
		params["enable_thinking"] = false
	}
}

type chatCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type chatChoice struct {
	Index int `json:"index"`
	Delta struct {
		Role             string            `json:"role"`
		Content          string            `json:"content"`
		Reasoning        string            `json:"reasoning"`
		ReasoningContent string            `json:"reasoning_content"`
		ReasoningDetails []json.RawMessage `json:"reasoning_details"`
		LegacyCall       json.RawMessage   `json:"function_call"`
		Refusal          string            `json:"refusal"`
		Calls            []chatCallDelta   `json:"tool_calls"`
	} `json:"delta"`
	Message json.RawMessage `json:"message"`
	Error   json.RawMessage `json:"error"`
	Finish  string          `json:"finish_reason"`
}

type chatUsage struct {
	Prompt     *int64          `json:"prompt_tokens"`
	Completion *int64          `json:"completion_tokens"`
	Cost       json.RawMessage `json:"cost"`
}

type chatEvent struct {
	Type    string          `json:"type"`
	Error   json.RawMessage `json:"error"`
	Choices []chatChoice    `json:"choices"`
	Usage   *chatUsage      `json:"usage"`
}

type pendingChatCall struct {
	id, name string
	args     strings.Builder
}

func streamChat(sse *sseReader, state *streamState, openRouter bool) (Turn, error) {
	var pending [maxCalls]*pendingChatCall
	var inputBytes int
	var finish string
	var refused bool
	var usage *Usage
	malformed := errors.New("unexpected AI Chat Completions stream event or choice")
	for {
		kind, data, err := sse.next(state.ctx)
		if err != nil {
			return Turn{Usage: usage}, err
		}
		if kind == "error" {
			return Turn{}, errors.New("AI provider reported a streaming error")
		}
		if kind != "" && kind != "message" {
			return Turn{}, malformed
		}
		if data == "[DONE]" {
			if finish == "" {
				return Turn{}, malformed
			}
			var calls []ToolCall
			for i, call := range pending {
				if call == nil {
					continue
				}
				if i != len(calls) {
					return Turn{Usage: usage}, malformed
				}
				calls = append(calls, ToolCall{ID: call.id, Name: call.name, Input: json.RawMessage(call.args.String())})
			}
			return state.finish(usage, calls, !refused && finish == "tool_calls", finish == "stop")
		}
		var event chatEvent
		if err := readEvent(data, &event); err != nil {
			return Turn{}, err
		}
		if event.Type == "error" || present(event.Error) {
			return Turn{Usage: usage}, errors.New("AI provider reported a streaming error")
		}
		if len(event.Choices) > 0 {
			choice := event.Choices[0]
			if len(event.Choices) != 1 || choice.Index != 0 || present(choice.Message) {
				return Turn{}, malformed
			}
			if present(choice.Error) {
				return Turn{}, errors.New("AI provider reported a streaming error")
			}
			d := choice.Delta
			if (d.Role != "" && d.Role != "assistant") || present(d.LegacyCall) {
				return Turn{}, malformed
			}
			reasoning := d.Reasoning != "" || d.ReasoningContent != "" || len(d.ReasoningDetails) != 0
			if finish != "" && !(openRouter && event.Usage != nil && choice.Finish == finish &&
				d.Content == "" && d.Refusal == "" && !reasoning && len(d.Calls) == 0) {
				// OpenRouter's accounting chunk repeats the finish reason with
				// an empty delta. No new output may follow the finish reason.
				return Turn{}, malformed
			}
			state.reasoning = state.reasoning || reasoning
			if err := state.emit(d.Content); err != nil {
				return Turn{}, err
			}
			if d.Refusal != "" {
				refused = true
				if err := state.emit(d.Refusal); err != nil {
					return Turn{}, err
				}
			}
			for _, d := range d.Calls {
				if d.Index == nil || *d.Index < 0 || *d.Index >= maxCalls || (d.Type != "" && d.Type != "function") {
					return Turn{}, malformed
				}
				call := pending[*d.Index]
				if call == nil {
					call = &pendingChatCall{}
					pending[*d.Index] = call
				}
				if !setIdentity(&call.id, d.ID, maxCallID) || !setIdentity(&call.name, d.Function.Name, 64) {
					return Turn{}, malformed
				}
				var args string
				if raw := d.Function.Arguments; len(raw) > 0 {
					if raw[0] != '"' || json.Unmarshal(raw, &args) != nil {
						return Turn{}, malformed
					}
				} else if d.ID == "" && d.Function.Name == "" {
					return Turn{}, malformed
				}
				inputBytes += len(args)
				if call.args.Len()+len(args) > maxToolInput || inputBytes > maxToolTurn {
					return Turn{}, malformed
				}
				call.args.WriteString(args)
			}
			finish = choice.Finish
		}
		if u := event.Usage; u != nil && finish != "" {
			var cost string
			if openRouter {
				cost = decimalCost(u.Cost)
			}
			usage = normalizedUsage(u.Prompt, u.Completion, cost)
		}
	}
}

func setIdentity(dst *string, value string, limit int) bool {
	if value == "" {
		return true
	}
	if len(value) > limit || (*dst != "" && *dst != value) {
		return false
	}
	*dst = value
	return true
}

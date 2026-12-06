package ai

import (
	"encoding/json"
	"errors"
	"strings"
)

func encodeMessages(params map[string]any, history []Message) {
	var system []string
	type item struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	}
	var messages []item
	appendBlock := func(role string, block map[string]any) {
		if i := len(messages) - 1; i >= 0 && messages[i].Role == role {
			messages[i].Content = append(messages[i].Content, block)
		} else {
			messages = append(messages, item{Role: role, Content: []map[string]any{block}})
		}
	}
	for _, msg := range history {
		switch msg.Role {
		case "system":
			system = append(system, msg.Content)
		case "tool":
			block := map[string]any{"type": "tool_result", "tool_use_id": msg.ToolCallID, "content": msg.Content}
			var status struct{ OK *bool }
			if json.Unmarshal([]byte(msg.Content), &status) == nil && status.OK != nil && !*status.OK {
				block["is_error"] = true
			}
			appendBlock("user", block)
		default:
			if msg.Content != "" {
				appendBlock(msg.Role, map[string]any{"type": "text", "text": msg.Content})
			}
			for _, call := range msg.Calls {
				appendBlock("assistant", map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": call.Input})
			}
		}
	}
	if len(system) > 0 {
		params["system"] = strings.Join(system, "\n\n")
	}
	params["messages"] = messages
	params["tools"] = draftTools
	params["thinking"] = map[string]string{"type": "disabled"}
}

type messagesUsage struct {
	Input  *int64 `json:"input_tokens"`
	Output *int64 `json:"output_tokens"`
}

type messagesEvent struct {
	Type    string `json:"type"`
	Index   *int   `json:"index"`
	Message struct {
		Content    []json.RawMessage `json:"content"`
		StopReason string            `json:"stop_reason"`
		Usage      messagesUsage     `json:"usage"`
	} `json:"message"`
	Block struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
		Text  string          `json:"text"`
	} `json:"content_block"`
	Delta struct {
		Type        string  `json:"type"`
		Text        string  `json:"text"`
		PartialJSON *string `json:"partial_json"`
		StopReason  string  `json:"stop_reason"`
	} `json:"delta"`
	Usage messagesUsage   `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type messageBlock struct {
	typ    string
	closed bool
	call   ToolCall
	args   strings.Builder
}

func streamMessages(sse *sseReader, state *streamState) (Turn, error) {
	var blocks []*messageBlock
	var seenStart bool
	var stop string
	var usage messagesUsage
	var open, callCount, inputBytes int
	malformed := errors.New("unexpected AI Messages stream event or block")
	for {
		kind, data, err := sse.next(state.ctx)
		if err != nil {
			if stop != "" {
				return Turn{Usage: normalizedUsage(usage.Input, usage.Output, "")}, err
			}
			return Turn{}, err
		}
		var event messagesEvent
		if kind == "error" {
			return Turn{}, errors.New("AI provider reported a streaming error")
		}
		if data == "[DONE]" {
			// SiliconFlow also documents a [DONE] sentinel for Messages.
			// It is not sufficient without the Messages stop reason and blocks.
			if kind != "" && kind != "message" {
				return Turn{}, malformed
			}
			event.Type = "message_stop"
		} else {
			if err := readEvent(data, &event); err != nil {
				return Turn{}, err
			}
			if kind != "" && kind != "message" && kind != event.Type {
				return Turn{}, malformed
			}
		}
		if event.Type == "error" || present(event.Error) {
			return Turn{}, errors.New("AI provider reported a streaming error")
		}
		if event.Type == "ping" {
			continue
		}
		if !seenStart && event.Type != "message_start" {
			return Turn{}, malformed
		}
		switch event.Type {
		case "message_start":
			if seenStart || len(event.Message.Content) != 0 || event.Message.StopReason != "" {
				return Turn{}, malformed
			}
			seenStart = true
			usage.Input = event.Message.Usage.Input
		case "content_block_start":
			if event.Index == nil || *event.Index != len(blocks) || len(blocks) >= 64 || stop != "" {
				return Turn{}, malformed
			}
			b := &messageBlock{typ: event.Block.Type}
			switch b.typ {
			case "text":
				if err := state.emit(event.Block.Text); err != nil {
					return Turn{}, err
				}
			case "thinking", "redacted_thinking":
				state.reasoning = true
			case "tool_use":
				inputBytes += len(event.Block.Input)
				callCount++
				if len(event.Block.Input) > maxToolInput || inputBytes > maxToolTurn || callCount > maxCalls {
					return Turn{}, malformed
				}
				b.call = ToolCall{ID: event.Block.ID, Name: event.Block.Name, Input: event.Block.Input}
			default:
				return Turn{}, malformed
			}
			blocks = append(blocks, b)
			open++
		case "content_block_delta", "content_block_stop":
			if event.Index == nil || *event.Index < 0 || *event.Index >= len(blocks) || stop != "" {
				return Turn{}, malformed
			}
			b := blocks[*event.Index]
			if b.closed {
				return Turn{}, malformed
			}
			if event.Type == "content_block_stop" {
				b.closed = true
				open--
				if b.args.Len() > 0 {
					b.call.Input = json.RawMessage(b.args.String())
				}
				continue
			}
			switch d := event.Delta; {
			case b.typ == "text" && d.Type == "text_delta":
				if err := state.emit(d.Text); err != nil {
					return Turn{}, err
				}
			case b.typ == "tool_use" && d.Type == "input_json_delta":
				// The block start may contain a complete object, or an empty
				// object as a placeholder for streamed arguments; never merge them.
				if d.PartialJSON == nil || (b.args.Len() == 0 && len(b.call.Input) > 0 && !emptyObject(b.call.Input)) {
					return Turn{}, malformed
				}
				partial := *d.PartialJSON
				inputBytes += len(partial)
				if b.args.Len()+len(partial) > maxToolInput || inputBytes > maxToolTurn {
					return Turn{}, malformed
				}
				b.args.WriteString(partial)
			case b.typ == "thinking" && (d.Type == "thinking_delta" || d.Type == "signature_delta"):
				// No thinking text is forwarded or replayed.
			default:
				return Turn{}, malformed
			}
		case "message_delta":
			if open != 0 || (stop != "" && event.Delta.StopReason != "" && stop != event.Delta.StopReason) {
				return Turn{}, malformed
			}
			if event.Delta.StopReason != "" {
				stop = event.Delta.StopReason
			}
			if event.Usage.Input != nil {
				usage.Input = event.Usage.Input
			}
			// Cumulative output on a nonterminal delta is not a final charge.
			// Require usage associated with a stop reason before releasing a hold.
			if event.Delta.StopReason != "" && event.Usage.Output != nil {
				usage.Output = event.Usage.Output
			}
		case "message_stop":
			if open != 0 || stop == "" {
				return Turn{}, malformed
			}
			calls := make([]ToolCall, 0, callCount)
			for _, b := range blocks {
				if b.typ == "tool_use" {
					calls = append(calls, b.call)
				}
			}
			return state.finish(normalizedUsage(usage.Input, usage.Output, ""), calls, stop == "tool_use", stop == "end_turn" || stop == "stop_sequence")
		default:
			return Turn{}, malformed
		}
	}
}

func emptyObject(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' && strings.TrimSpace(s[1:len(s)-1]) == ""
}

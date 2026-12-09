package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	DeepSeekBaseURL      = "https://api.deepseek.com/anthropic"
	anthropicMessagesURL = "https://api.anthropic.com/v1/messages"
	anthropicVersion     = "2023-06-01"

	anthropicCacheTTL = "1h"
	// Empty omits ttl and leaves cache lifetime to the endpoint. DeepSeek
	// manages its cache automatically and ignores Anthropic cache controls.
	anthropicCompatibleCacheTTL = ""
)

// AnthropicProvider speaks the Anthropic Messages API with an API key.
// Current models think adaptively and can't turn thinking off, so this run's
// assistant blocks, signed thinking included, are replayed verbatim with the
// tool results. The tools and system prompt, and the conversation so far, are
// marked for prompt caching.
type AnthropicProvider struct {
	Client          *http.Client
	URL, Key, Model string
	MaxTokens       int
	Effort          string // output_config.effort; empty uses the model default.
	Thinking        string // "enabled" or "disabled"; empty uses the model default.
	cacheTTL        string // Empty omits the duration for compatible endpoints.
}

var _ Provider = AnthropicProvider{}

// Anthropic uses an API key from the Claude Console.
func Anthropic(key string) AnthropicProvider {
	return AnthropicProvider{URL: anthropicMessagesURL, Key: key, MaxTokens: 32000, cacheTTL: anthropicCacheTTL}.With(AnthropicModels[0])
}

// AnthropicCompatible targets another vendor's Messages endpoint by base URL,
// as nous does, e.g. DeepSeek at https://api.deepseek.com/anthropic.
func AnthropicCompatible(baseURL, key, model, thinking string) AnthropicProvider {
	return AnthropicProvider{
		URL: strings.TrimSuffix(baseURL, "/") + "/v1/messages", Key: key, Model: model,
		MaxTokens: 32000, Thinking: thinking, cacheTTL: anthropicCompatibleCacheTTL,
	}
}

func (p AnthropicProvider) Turn(ctx context.Context, req Request) (Turn, error) {
	if err := checkRequest(ctx, p.Key, p.Model, req); err != nil {
		return Turn{}, err
	}
	if p.MaxTokens <= 0 {
		return Turn{}, errors.New("Anthropic provider requires a positive token limit")
	}
	header := http.Header{"X-Api-Key": {p.Key}, "Anthropic-Version": {anthropicVersion}}
	body, err := openStream(ctx, p.Client, p.URL, header, p.params(req))
	if err != nil {
		return Turn{}, err
	}
	defer body.Close()
	turn, err := streamAnthropic(newSSE(body), &streamState{ctx: ctx, onText: req.OnText})
	if turn.Usage != nil {
		turn.Usage.Model = p.Model
	}
	return turn, err
}

func (p AnthropicProvider) params(req Request) map[string]any {
	cache := map[string]string{"type": "ephemeral"}
	if p.cacheTTL != "" {
		cache["ttl"] = p.cacheTTL
	}
	type message struct {
		Role    string `json:"role"`
		Content []any  `json:"content"`
	}
	var messages []message
	add := func(role string, block any) {
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content = append(messages[n-1].Content, block)
		} else {
			messages = append(messages, message{Role: role, Content: []any{block}})
		}
	}
	for i, m := range req.Messages {
		switch {
		case req.Screenshot != nil && i == req.screenshotIndex && m.Role == "user":
			add("user", map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": req.Screenshot.MIME, "data": req.Screenshot.Base64}})
			add("user", map[string]any{"type": "text", "text": m.Content})
		case m.Role == "tool":
			block := map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}
			var status struct{ OK *bool }
			if json.Unmarshal([]byte(m.Content), &status) == nil && status.OK != nil && !*status.OK {
				block["is_error"] = true
			}
			add("user", block)
		case len(m.replay) > 0:
			for _, item := range m.replay {
				add("assistant", item)
			}
		default:
			if m.Content != "" {
				add(m.Role, map[string]any{"type": "text", "text": m.Content})
			}
			for _, call := range m.Calls {
				add("assistant", map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": call.Input})
			}
		}
	}
	// The last message is the newest prompt or tool results: cache through it
	// so the next round of this run reads the whole conversation from cache.
	if n := len(messages); n > 0 {
		last := messages[n-1].Content
		if block, ok := last[len(last)-1].(map[string]any); ok {
			block["cache_control"] = cache
		}
	}
	params := map[string]any{"model": p.Model, "max_tokens": outputLimit(p.MaxTokens, req.MaxOutput), "stream": true, "messages": messages}
	if len(req.Tools) > 0 {
		params["tools"] = req.Tools
	}
	var system []map[string]any
	// Like Nous, checkpoint the stable file block separately so changes in
	// the instructions after it can still reuse it when the tool set is stable.
	for _, text := range []string{req.ProjectContext, req.System} {
		if text != "" {
			system = append(system, map[string]any{"type": "text", "text": text, "cache_control": cache})
		}
	}
	if len(system) > 0 {
		params["system"] = system
	}
	if p.Effort != "" {
		params["output_config"] = map[string]string{"effort": p.Effort}
	}
	if p.Thinking != "" {
		params["thinking"] = map[string]string{"type": p.Thinking}
	}
	return params
}

type anthropicUsage struct {
	Input      *int64 `json:"input_tokens"`
	CacheWrite *int64 `json:"cache_creation_input_tokens"`
	CacheRead  *int64 `json:"cache_read_input_tokens"`
	Output     *int64 `json:"output_tokens"`
}

// merge keeps the latest reported value of each count.
func (u *anthropicUsage) merge(next anthropicUsage) {
	for _, f := range []struct{ dst, src **int64 }{{&u.Input, &next.Input}, {&u.CacheWrite, &next.CacheWrite}, {&u.CacheRead, &next.CacheRead}, {&u.Output, &next.Output}} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}
}

// Anthropic input_tokens excludes cache reads and writes; Usage.Input is the total.
func (u anthropicUsage) usage() *Usage {
	in, okIn := tokenCount(u.Input)
	out, okOut := tokenCount(u.Output)
	if !okIn || !okOut {
		return nil
	}
	write, _ := tokenCount(u.CacheWrite)
	read, _ := tokenCount(u.CacheRead)
	return &Usage{Input: in + write + read, CacheRead: read, CacheWrite: write, Output: out}
}

type anthropicEvent struct {
	Type    string `json:"type"`
	Index   *int   `json:"index"`
	Message struct {
		Content    []json.RawMessage `json:"content"`
		StopReason string            `json:"stop_reason"`
		Usage      anthropicUsage    `json:"usage"`
	} `json:"message"`
	Block struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Data      string          `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type        string  `json:"type"`
		Text        string  `json:"text"`
		Thinking    string  `json:"thinking"`
		Signature   string  `json:"signature"`
		PartialJSON *string `json:"partial_json"`
		StopReason  string  `json:"stop_reason"`
	} `json:"delta"`
	Usage anthropicUsage  `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type anthropicBlock struct {
	typ, data string
	closed    bool
	text      strings.Builder // text, or thinking text
	signature strings.Builder
	call      ToolCall
	args      strings.Builder
}

// replay is the block exactly as the API must receive it back.
func (b *anthropicBlock) replay() (json.RawMessage, bool, error) {
	var v map[string]any
	switch b.typ {
	case "text":
		if b.text.Len() == 0 {
			return nil, false, nil // The API rejects empty text blocks.
		}
		v = map[string]any{"type": "text", "text": b.text.String()}
	case "thinking":
		v = map[string]any{"type": "thinking", "thinking": b.text.String(), "signature": b.signature.String()}
	case "redacted_thinking":
		v = map[string]any{"type": "redacted_thinking", "data": b.data}
	case "tool_use":
		v = map[string]any{"type": "tool_use", "id": b.call.ID, "name": b.call.Name, "input": b.call.Input}
	}
	raw, err := json.Marshal(v)
	return raw, true, err
}

func streamAnthropic(sse *sseReader, state *streamState) (Turn, error) {
	var blocks []*anthropicBlock
	var seenStart bool
	var stop string
	var usage anthropicUsage
	var open, callCount, inputBytes int
	malformed := errors.New("unexpected AI Messages stream event or block")
	for {
		kind, data, err := sse.next(state.ctx)
		if err != nil {
			return Turn{Usage: usage.usage()}, err
		}
		if kind == "error" {
			return Turn{Usage: usage.usage()}, errors.New("AI provider reported a streaming error")
		}
		var event anthropicEvent
		if err := readEvent(data, &event); err != nil {
			return Turn{}, err
		}
		if kind != "" && kind != "message" && kind != event.Type {
			return Turn{}, malformed
		}
		if event.Type == "error" || present(event.Error) {
			return Turn{Usage: usage.usage()}, errors.New("AI provider reported a streaming error")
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
			usage.merge(event.Message.Usage)
		case "content_block_start":
			if event.Index == nil || *event.Index != len(blocks) || len(blocks) >= 64 || stop != "" {
				return Turn{}, malformed
			}
			b := &anthropicBlock{typ: event.Block.Type}
			switch b.typ {
			case "text":
				b.text.WriteString(event.Block.Text)
				if err := state.emit(event.Block.Text); err != nil {
					return Turn{}, err
				}
			case "thinking":
				b.text.WriteString(event.Block.Thinking)
				b.signature.WriteString(event.Block.Signature)
			case "redacted_thinking":
				if event.Block.Data == "" {
					return Turn{}, malformed
				}
				b.data = event.Block.Data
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
				b.text.WriteString(d.Text)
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
			case b.typ == "thinking" && d.Type == "thinking_delta":
				// Thinking is kept only for replay; it is never shown or stored.
				b.text.WriteString(d.Thinking)
			case b.typ == "thinking" && d.Type == "signature_delta":
				b.signature.WriteString(d.Signature)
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
			usage.merge(event.Usage)
		case "message_stop":
			if open != 0 || stop == "" {
				return Turn{Usage: usage.usage()}, malformed
			}
			calls := make([]ToolCall, 0, callCount)
			replay := make([]json.RawMessage, 0, len(blocks))
			for _, b := range blocks {
				if b.typ == "tool_use" {
					calls = append(calls, b.call)
				}
				raw, keep, err := b.replay()
				if err != nil {
					return Turn{Usage: usage.usage()}, malformed
				}
				if keep {
					replay = append(replay, raw)
				}
			}
			turn, err := state.finish(usage.usage(), calls, replay, stop == "tool_use", stop == "end_turn" || stop == "stop_sequence")
			turn.Refused = stop == "refusal"
			return turn, err
		default:
			return Turn{}, malformed
		}
	}
}

func emptyObject(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' && strings.TrimSpace(s[1:len(s)-1]) == ""
}

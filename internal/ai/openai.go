package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

var (
	ErrCredentialChanged    = errors.New("AI credential removed, replaced, or expired")
	ErrCredentialUnreadable = errors.New("saved AI credential could not be decrypted")
)

const (
	openAIResponsesURL = "https://api.openai.com/v1/responses"
	codexResponsesURL  = "https://chatgpt.com/backend-api/codex/responses"
	codexInstructions  = "Follow the instructions in the leading developer message."
)

// OpenAIProvider speaks the OpenAI Responses API statelessly (store: false):
// every call resends the history, with this run's output items, including
// encrypted reasoning, replayed as-is.
type OpenAIProvider struct {
	Client          *http.Client
	URL, Key, Model string
	MaxTokens       int    // Not sent for Codex.
	Effort          string // reasoning.effort; empty leaves the model default.
	codex           bool
	codexAccount    string
}

var _ Provider = OpenAIProvider{}

// OpenAI uses an API key from the OpenAI API dashboard.
func OpenAI(key string) OpenAIProvider {
	return OpenAIProvider{URL: openAIResponsesURL, Key: key, MaxTokens: 8192}.With(OpenAIModels[0])
}

// OpenAICodex sends a Codex bearer only to the Codex Responses endpoint.
func OpenAICodex(token, account string) OpenAIProvider {
	return OpenAIProvider{URL: codexResponsesURL, Key: token, codex: true, codexAccount: account}.With(CodexModels[0])
}

func (p OpenAIProvider) Turn(ctx context.Context, req Request) (Turn, error) {
	if err := checkRequest(ctx, p.Key, p.Model, req); err != nil {
		return Turn{}, err
	}
	if p.MaxTokens <= 0 && !p.codex {
		return Turn{}, errors.New("OpenAI provider requires a positive token limit")
	}
	header := http.Header{"Authorization": {"Bearer " + p.Key}}
	if p.codex {
		if p.codexAccount != "" {
			header.Set("ChatGPT-Account-ID", p.codexAccount)
		}
		if req.PromptCacheKey != "" {
			header.Set("session-id", req.PromptCacheKey)
		}
	}
	body, err := openStream(ctx, p.Client, p.URL, header, p.params(req))
	if err != nil {
		return Turn{}, err
	}
	defer body.Close()
	turn, err := streamResponses(newSSE(body), &streamState{ctx: ctx, onText: req.OnText})
	if turn.Usage != nil {
		turn.Usage.Model = p.Model
	}
	return turn, err
}

func (p OpenAIProvider) params(req Request) map[string]any {
	system := req.System
	if req.ProjectContext != "" {
		system = req.ProjectContext + "\n\n" + system
	}
	input := make([]any, 0, len(req.Messages)+1)
	if p.codex && system != "" {
		// Keep instructions in the cacheable input prefix on the OAuth endpoint.
		input = append(input, map[string]any{"role": "developer", "content": system})
	}
	for i, m := range req.Messages {
		switch {
		case req.Screenshot != nil && i == req.screenshotIndex && m.Role == "user":
			input = append(input, map[string]any{"role": "user", "content": []any{
				map[string]string{"type": "input_text", "text": m.Content},
				map[string]string{"type": "input_image", "image_url": "data:" + req.Screenshot.MIME + ";base64," + req.Screenshot.Base64, "detail": "auto"},
			}})
		case m.Role == "tool":
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
		case len(m.replay) > 0:
			for _, item := range m.replay {
				input = append(input, item)
			}
		default:
			if len(m.Calls) == 0 || m.Content != "" {
				input = append(input, map[string]any{"role": m.Role, "content": m.Content})
			}
			for _, call := range m.Calls {
				input = append(input, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Input)})
			}
		}
	}
	tools := make([]map[string]any, 0, len(req.Tools))
	for _, def := range req.Tools {
		tools = append(tools, map[string]any{"type": "function", "name": def.Name, "description": def.Description, "parameters": def.InputSchema, "strict": false})
	}
	params := map[string]any{"model": p.Model, "stream": true, "store": false, "input": input, "tools": tools}
	if p.codex {
		params["instructions"] = codexInstructions
		params["include"] = []string{"reasoning.encrypted_content"}
	} else {
		params["max_output_tokens"] = outputLimit(p.MaxTokens, req.MaxOutput)
		if system != "" {
			params["instructions"] = system
		}
	}
	if req.PromptCacheKey != "" {
		params["prompt_cache_key"] = req.PromptCacheKey
	}
	if p.Effort != "" {
		params["reasoning"] = map[string]string{"effort": p.Effort}
	}
	return params
}

type responsesUsage struct {
	Input   *int64 `json:"input_tokens"`
	Output  *int64 `json:"output_tokens"`
	Details struct {
		Cached *int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

// Responses input_tokens already includes cached tokens.
func (u responsesUsage) usage() *Usage {
	in, okIn := tokenCount(u.Input)
	out, okOut := tokenCount(u.Output)
	if !okIn || !okOut {
		return nil
	}
	cached, _ := tokenCount(u.Details.Cached)
	return &Usage{Input: in, CacheRead: min(cached, in), Output: out}
}

type responsesEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Response struct {
		Status string            `json:"status"`
		Output []json.RawMessage `json:"output"`
		Usage  responsesUsage    `json:"usage"`
	} `json:"response"`
}

// Use the ordered terminal output for tool calls and reasoning replay, not
// partial argument deltas. Only text/refusal deltas are rendered live.
func streamResponses(sse *sseReader, s *streamState) (Turn, error) {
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
			return finishResponses(s, e)
		case "response.failed", "response.incomplete", "response.cancelled", "error":
			return Turn{Usage: e.Response.Usage.usage()}, errors.New("Responses request did not complete")
		}
	}
}

func finishResponses(s *streamState, e responsesEvent) (Turn, error) {
	usage := e.Response.Usage.usage()
	failed := Turn{Usage: usage}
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
			if (item.Status != "" && item.Status != "completed") || item.Namespace != "" {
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
	turn, err := s.finish(usage, calls, replay, !refused, len(calls) == 0)
	turn.Refused = refused
	return turn, err
}

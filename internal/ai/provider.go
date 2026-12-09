package ai

import (
	"context"
	"encoding/json"
)

// Message is one provider-neutral transcript entry. Assistant tool calls are
// in Calls; each result follows as a "tool" message with the call's ID.
type Message struct {
	Role, Content string
	Calls         []ToolCall
	ToolCallID    string
	replay        []json.RawMessage // The provider's own assistant items, replayed verbatim within one run.
}

type ToolCall struct {
	ID, Name string
	Input    json.RawMessage
}

// ToolDef is a function tool offered to the model.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Usage reports one model call. Input counts every prompt token, including
// cache reads and writes, so it is the size of the context the model saw.
type Usage struct {
	Model                                string
	Input, CacheRead, CacheWrite, Output int64
}

type Turn struct {
	Text    string
	Refused bool
	Calls   []ToolCall
	Usage   *Usage // nil if the provider reported no counts
	replay  []json.RawMessage
}

// Request is one model call: the system prompt, the conversation so far and
// the tools on offer. OnText receives visible text deltas synchronously.
type Request struct {
	System          string
	ProjectContext  string // Stable, trusted system file context; never part of Messages.
	PromptCacheKey  string // Opaque per-chat routing key for OpenAI; not provider state.
	Messages        []Message
	Tools           []ToolDef
	MaxOutput       int // Optional lower output limit; Codex does not accept it.
	OnText          func(string) error
	Screenshot      *Screenshot // Attached to the originating user prompt for this run only.
	screenshotIndex int
}

// Provider completes one model turn. Text is the complete visible text of the
// turn, not just its last delta. An error makes all output unusable for
// execution, but Usage may still report tokens the call consumed. Providers
// must not retain the request or its messages after Turn returns.
type Provider interface {
	Turn(ctx context.Context, req Request) (Turn, error)
}

func outputLimit(defaultLimit, requested int) int {
	if requested > 0 {
		return min(defaultLimit, requested)
	}
	return defaultLimit
}

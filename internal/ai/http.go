package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// HTTPProvider speaks SiliconFlow CN Messages ("messages") or Chat Completions
// ("chat"), OpenRouter ("openrouter"), or direct OpenAI Chat Completions
// ("openai"). URL must be the trusted full endpoint (HTTPS, or loopback HTTP
// for fixtures).
// Key, Model and positive MaxTokens are required. Cave must verify the selected
// model honors the reasoning/output limits before enabling a paid profile.
type HTTPProvider struct {
	Client                    *http.Client
	URL, Key, Model, Protocol string
	MaxTokens                 int
	OpenRouterUpstream        string // Optional OpenRouter upstream provider slug to pin.
}

var _ Provider = HTTPProvider{}

// HTTPStatusError deliberately omits the upstream body and headers.
type HTTPStatusError struct{ Code int }

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("AI provider returned HTTP %d", e.Code) }

const (
	maxEventBytes  = 256 << 10
	maxStreamBytes = 4 << 20
	maxRequest     = 1 << 20
)

func (p HTTPProvider) Turn(ctx context.Context, messages []Message, onText func(string) error) (Turn, error) {
	if err := ctx.Err(); err != nil {
		return Turn{}, err
	}
	if strings.TrimSpace(p.Key) == "" || strings.TrimSpace(p.Model) == "" || p.MaxTokens <= 0 {
		return Turn{}, errors.New("AI HTTP provider requires a key, model and positive token limit")
	}
	if len(messages) == 0 {
		return Turn{}, errors.New("AI HTTP provider requires message history")
	}
	if err := checkHistory(messages); err != nil {
		return Turn{}, err
	}
	params := map[string]any{"model": p.Model, "stream": true}
	switch p.Protocol {
	case "messages":
		params["max_tokens"] = p.MaxTokens
		encodeMessages(params, messages)
	case "chat", "openrouter":
		params["max_tokens"] = p.MaxTokens
		encodeChat(params, messages, p.Protocol, p.OpenRouterUpstream)
	case "openai":
		params["max_completion_tokens"] = p.MaxTokens
		params["reasoning_effort"] = "none"
		params["store"] = false
		encodeChat(params, messages, p.Protocol, "")
	default:
		return Turn{}, errors.New("unknown AI HTTP provider protocol")
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(params); err != nil {
		return Turn{}, fmt.Errorf("encode AI provider request: %w", err)
	}
	if body.Len() > maxRequest {
		return Turn{}, errors.New("encoded AI provider request exceeds the byte limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(body.Bytes()))
	if err != nil || req.URL.Hostname() == "" || req.URL.User != nil || req.URL.Fragment != "" {
		return Turn{}, errors.New("invalid AI provider endpoint URL")
	}
	if req.URL.Scheme != "https" {
		ip, _ := netip.ParseAddr(req.URL.Hostname())
		if req.URL.Scheme != "http" || !ip.IsLoopback() {
			return Turn{}, errors.New("AI provider endpoint requires HTTPS (except loopback fixtures)")
		}
	}
	req.GetBody = nil // Do not allow net/http to replay a paid request body.
	req.Header.Set("Authorization", "Bearer "+p.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	client := http.DefaultClient
	if p.Client != nil {
		client = p.Client
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.Timeout == 0 {
		c.Timeout = 90 * time.Second
	}
	resp, err := c.Do(req)
	if err != nil {
		return Turn{}, fmt.Errorf("AI provider request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Do not return response bodies, which may contain credentials or draft text.
		return Turn{}, &HTTPStatusError{Code: resp.StatusCode}
	}
	state := streamState{ctx: ctx, onText: onText}
	sse := newSSE(resp.Body)
	if p.Protocol == "messages" {
		return streamMessages(sse, &state)
	}
	return streamChat(sse, &state, p.Protocol == "openrouter")
}

type sseReader struct {
	scanner *bufio.Scanner
	limited *io.LimitedReader
}

func newSSE(r io.Reader) *sseReader {
	limited := &io.LimitedReader{R: r, N: maxStreamBytes + 1}
	s := bufio.NewScanner(limited)
	s.Buffer(make([]byte, 4096), maxEventBytes)
	return &sseReader{scanner: s, limited: limited}
}

// next dispatches only blank-line-terminated SSE frames. Comments/keepalives
// and multi-line data are supported; clean EOF is not a turn terminator.
func (r *sseReader) next(ctx context.Context) (event, data string, err error) {
	var b strings.Builder
	for r.scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if r.limited.N == 0 {
			return "", "", errors.New("AI provider stream exceeds the byte limit")
		}
		line := r.scanner.Text()
		if line == "" {
			if b.Len() > 0 {
				return event, strings.TrimSuffix(b.String(), "\n"), nil
			}
			if event == "error" {
				return "", "", errors.New("AI provider reported a streaming error")
			}
			event = ""
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			if len(value)+1 > maxEventBytes-b.Len() {
				return "", "", errors.New("AI provider event exceeds the byte limit")
			}
			b.WriteString(value)
			b.WriteByte('\n')
		}
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if err := r.scanner.Err(); err != nil {
		return "", "", fmt.Errorf("read AI provider stream: %w", err)
	}
	return "", "", fmt.Errorf("AI provider stream ended before a terminal event: %w", io.ErrUnexpectedEOF)
}

type streamState struct {
	ctx       context.Context
	onText    func(string) error
	text      strings.Builder
	reasoning bool
}

func (s *streamState) emit(delta string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if len(delta) > maxVisible-s.text.Len() {
		return errors.New("AI provider text exceeds the byte limit")
	}
	s.text.WriteString(delta)
	if delta != "" && s.onText != nil {
		return s.onText(delta)
	}
	return nil
}

func (s *streamState) finish(usage *Usage, calls []ToolCall, toolStop, normalStop bool) (Turn, error) {
	// Finalized usage can still be settled if output was invalid or hit its cap.
	failed := Turn{Usage: usage}
	if err := s.ctx.Err(); err != nil {
		return failed, err
	}
	if !(toolStop && len(calls) > 0 || normalStop && len(calls) == 0) {
		return failed, errors.New("AI provider stopped without a complete text or tool turn")
	}
	if s.reasoning && len(calls) > 0 {
		return failed, errors.New("AI provider returned reasoning with tools; this profile must disable reasoning for tool replay")
	}
	if err := validateCalls(calls); err != nil {
		return failed, err
	}
	return Turn{Text: s.text.String(), Calls: calls, Usage: usage}, nil
}

func readEvent(data string, dst any) error {
	raw := []byte(data)
	if !validJSONObject(raw) || json.Unmarshal(raw, dst) != nil {
		return errors.New("invalid AI provider stream event JSON")
	}
	return nil
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

func normalizedUsage(input, output *int64, cost string) *Usage {
	u := Usage{PromptTokens: -1, CompletionTokens: -1, Cost: cost}
	if input != nil && *input >= 0 {
		u.PromptTokens = *input
	}
	if output != nil && *output >= 0 {
		u.CompletionTokens = *output
	}
	if cost == "" && (u.PromptTokens < 0 || u.CompletionTokens < 0) {
		return nil
	}
	return &u
}

// decimalCost never rounds through a float. JSON validates the number grammar;
// bound exponent expansion and turn scientific notation into a plain decimal.
func decimalCost(raw json.RawMessage) string {
	s := string(raw)
	if len(s) == 0 || len(s) > 128 || s[0] < '0' || s[0] > '9' || !json.Valid(raw) {
		return ""
	}
	i := strings.IndexAny(s, "eE")
	if i < 0 {
		return s
	}
	shift, err := strconv.Atoi(s[i+1:])
	if err != nil || shift < -128 || shift > 128 {
		return ""
	}
	whole, frac, _ := strings.Cut(s[:i], ".")
	digits := whole + frac
	point := len(whole) + shift
	if point <= 0 {
		return "0." + strings.Repeat("0", -point) + digits
	}
	if point >= len(digits) {
		s = digits + strings.Repeat("0", point-len(digits))
	} else {
		s = digits[:point] + "." + digits[point:]
	}
	s = strings.TrimLeft(s, "0")
	if s == "" || s[0] == '.' {
		s = "0" + s
	}
	return s
}

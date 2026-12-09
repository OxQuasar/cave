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
	"strings"
	"time"
)

// HTTPStatusError deliberately omits the upstream body and headers.
type HTTPStatusError struct{ Code int }

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("AI provider returned HTTP %d", e.Code) }

const (
	maxEventBytes  = 256 << 10
	maxStreamBytes = 4 << 20
	maxRequest     = 4 << 20
)

// checkRequest validates what every provider sends before any network call.
func checkRequest(ctx context.Context, key, model string, req Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(key) == "" || strings.TrimSpace(model) == "" {
		return errors.New("AI provider requires a key and model")
	}
	if len(req.Messages) == 0 {
		return errors.New("AI provider requires message history")
	}
	return checkHistory(req.Messages)
}

// openStream posts one JSON request and returns the SSE body. The URL must be
// trusted (HTTPS, or HTTP on loopback for fixtures). It never follows
// redirects or replays a request, and never returns upstream error bodies,
// which may contain credentials or draft text.
func openStream(ctx context.Context, client *http.Client, url string, header http.Header, params map[string]any) (io.ReadCloser, error) {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(params); err != nil {
		return nil, fmt.Errorf("encode AI provider request: %w", err)
	}
	if body.Len() > maxRequest {
		return nil, errors.New("encoded AI provider request exceeds the byte limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body.Bytes()))
	if err != nil || req.URL.Hostname() == "" || req.URL.User != nil || req.URL.Fragment != "" {
		return nil, errors.New("invalid AI provider endpoint URL")
	}
	if req.URL.Scheme != "https" {
		ip, _ := netip.ParseAddr(req.URL.Hostname())
		if req.URL.Scheme != "http" || !ip.IsLoopback() {
			return nil, errors.New("AI provider endpoint requires HTTPS (except loopback fixtures)")
		}
	}
	req.GetBody = nil // Do not allow net/http to replay a paid request body.
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.Timeout == 0 {
		c.Timeout = 90 * time.Second
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("AI provider request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &HTTPStatusError{Code: resp.StatusCode}
	}
	return resp.Body, nil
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
	ctx    context.Context
	onText func(string) error
	text   strings.Builder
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

func (s *streamState) finish(usage *Usage, calls []ToolCall, replay []json.RawMessage, toolStop, normalStop bool) (Turn, error) {
	// Reported usage is kept even if output was invalid or hit its cap.
	failed := Turn{Usage: usage}
	if err := s.ctx.Err(); err != nil {
		return failed, err
	}
	if !(toolStop && len(calls) > 0 || normalStop && len(calls) == 0) {
		return failed, errors.New("AI provider stopped without a complete text or tool turn")
	}
	if err := validateCalls(calls); err != nil {
		return failed, err
	}
	turn := Turn{Text: s.text.String(), Calls: calls, Usage: usage}
	if len(calls) > 0 {
		turn.replay = replay
	}
	return turn, nil
}

func readEvent(data string, dst any) error {
	raw := []byte(data)
	if !validJSONObject(raw) || json.Unmarshal(raw, dst) != nil {
		return errors.New("invalid AI provider stream event JSON")
	}
	return nil
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

// tokenCount accepts only a reported, non-negative count.
func tokenCount(n *int64) (int64, bool) {
	if n == nil || *n < 0 {
		return 0, false
	}
	return *n, true
}

// Package chatrun connects authenticated app requests to the draft-scoped AI runner.
package chatrun

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

const (
	maxPrompt  = 4000
	runTimeout = 2 * time.Minute
)

//go:embed guidance.md
var guidance string

type Service struct {
	Store       *store.Store
	Provider    func(userID string) ai.Provider
	PreviewLink func(pageID, revisionID string) string
	Log         *slog.Logger
}

// ServeRun is called only by the trusted, authenticated web handler. It also
// acquires an owner-scoped run lock and reads the draft through the store.
func (s Service) ServeRun(w http.ResponseWriter, r *http.Request, u store.User, t store.Thread, override ai.Provider) {
	prompt, err := readPrompt(w, r)
	if err != nil {
		http.Error(w, "Enter a valid prompt of up to 4000 characters", http.StatusBadRequest)
		return
	}
	p := override
	if p == nil && s.Provider != nil {
		p = s.Provider(u.ID)
	}
	if p == nil {
		http.Error(w, "No AI provider is configured for this chat.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), runTimeout)
	defer cancel()
	release, err := s.Store.HoldThread(ctx, t.ID, u.ID)
	if err != nil {
		s.preflightError(w, "lock thread", err)
		return
	}
	defer release()
	d, err := s.Store.GetDraft(ctx, t.PageID, u.ID)
	if err != nil {
		s.preflightError(w, "load draft", err)
		return
	}
	rev, err := s.Store.Revision(ctx, d.PageID, d.HeadID)
	if err != nil {
		s.preflightError(w, "load draft revision", err)
		return
	}
	images, err := s.Store.RevisionImagePaths(ctx, d.PageID, d.HeadID)
	if err != nil {
		s.preflightError(w, "load draft images", err)
		return
	}
	history, err := s.Store.RecentMessages(ctx, t.ID, 40)
	if err != nil {
		s.preflightError(w, "load transcript", err)
		return
	}
	if err := s.Store.AppendMessage(ctx, t.ID, "user", prompt); err != nil {
		s.preflightError(w, "save prompt", err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	stream := eventStream{w: w, controller: http.NewResponseController(w)}
	if err := stream.send("ready", struct{}{}); err != nil {
		return
	}
	link := func(pageID, revisionID string) string {
		if s.PreviewLink == nil {
			return ""
		}
		return s.PreviewLink(pageID, revisionID)
	}
	commit := func(files map[string]string) error {
		next, err := s.Store.CommitDraft(ctx, d, files)
		if err != nil {
			return err
		}
		d.HeadID = next.ID
		return stream.send("preview_updated", struct {
			URL        string `json:"url"`
			RevisionID string `json:"revision_id"`
		}{link(next.PageID, next.ID), next.ID})
	}
	var visible strings.Builder
	_, err = ai.Run(ctx, p, modelHistory(history, prompt, images...), rev.Files, commit, func(text string) error {
		if err := stream.send("text_delta", struct {
			Text string `json:"text"`
		}{text}); err != nil {
			return err
		}
		visible.WriteString(text)
		return nil
	})
	if text := visible.String(); ctx.Err() == nil && strings.TrimSpace(text) != "" {
		if err != nil {
			text += "\n\n[Run interrupted.]"
		}
		// Persist delivered text while the thread lock is still held, including
		// text from a run that stopped after a tool or budget error.
		err = errors.Join(err, s.Store.AppendMessage(ctx, t.ID, "assistant", strings.ReplaceAll(text, "\x00", "\uFFFD")))
	}
	if err != nil {
		if r.Context().Err() == nil {
			message := runError(err)
			if override != nil {
				message = openAIRunError(err)
				// Do not log arbitrary upstream errors for user credentials.
				s.logger().Warn("OpenAI chat run failed", "thread", t.ID, "message", message)
			} else {
				s.logger().Warn("chat run failed", "thread", t.ID, "error", err)
			}
			_ = stream.send("error", struct {
				Message string `json:"message"`
			}{message})
		}
		return
	}
	_ = stream.send("done", struct{}{})
}

func readPrompt(w http.ResponseWriter, r *http.Request) (string, error) {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	d.DisallowUnknownFields()
	var body struct {
		Prompt string `json:"prompt"`
	}
	if err := d.Decode(&body); err != nil {
		return "", err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return "", errors.New("unexpected JSON after prompt")
	}
	p := strings.TrimSpace(body.Prompt)
	if p == "" || strings.ContainsRune(p, 0) || utf8.RuneCountInString(p) > maxPrompt {
		return "", errors.New("invalid prompt")
	}
	return p, nil
}

func modelHistory(history []store.Message, prompt string, images ...string) []ai.Message {
	// Keep a suffix below the runner's separate per-turn context limit so
	// older transcript entries don't permanently prevent new turns.
	const bytes = 64 << 10
	i, total := len(history), len(prompt)
	for i > 0 && total+len(history[i-1].Content)+16 <= bytes {
		i--
		total += len(history[i].Content) + 16
	}
	for i < len(history) && history[i].Role != "user" {
		i++
	}
	messages := make([]ai.Message, 0, len(history)-i+2)
	ref := "Reference file: guidance.md\n\n" + guidance
	if len(images) > 0 {
		ref += "\nUploaded image paths in this draft:\n" + strings.Join(images, "\n")
	}
	messages = append(messages, ai.Message{Role: "user", Content: ref})
	for _, m := range history[i:] {
		messages = append(messages, ai.Message{Role: m.Role, Content: m.Content})
	}
	return append(messages, ai.Message{Role: "user", Content: prompt})
}

func (s Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s Service) preflightError(w http.ResponseWriter, step string, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		http.Error(w, runError(err), http.StatusConflict)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		http.Error(w, "Not found", http.StatusNotFound)
	default:
		s.logger().Error("chat could not start", "step", step, "error", err)
		http.Error(w, "Chat could not start", http.StatusInternalServerError)
	}
}

func runError(err error) string {
	switch {
	case errors.Is(err, store.ErrBudget):
		return "Chat is paused because a credit limit was reached."
	case errors.Is(err, store.ErrConflict):
		return "A run is active or the draft changed. Reload the editor and try again."
	case errors.Is(err, context.DeadlineExceeded):
		return "The run timed out. Any saved changes are still in your draft."
	default:
		return "Chat could not finish. Any saved changes are still in your draft."
	}
}

func openAIRunError(err error) string {
	if errors.Is(err, ai.ErrCredentialChanged) {
		return "Your OpenAI connection changed or expired. Reload and check AI settings on your homepage."
	}
	var status *ai.HTTPStatusError
	if errors.As(err, &status) {
		switch status.Code {
		case http.StatusUnauthorized:
			return "OpenAI rejected your API key or Codex token. Check AI settings on your homepage."
		case http.StatusPaymentRequired, http.StatusTooManyRequests:
			return "OpenAI rejected the request. Check your plan or API usage limits before trying again."
		case http.StatusForbidden, http.StatusNotFound:
			return "OpenAI did not grant access to the model. Check your ChatGPT plan or API project permissions."
		}
	}
	return runError(err)
}

type eventStream struct {
	w          http.ResponseWriter
	controller *http.ResponseController
}

func (s eventStream) send(name string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, payload); err != nil {
		return err
	}
	return s.controller.Flush()
}

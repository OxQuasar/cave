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

// Build the stable system-file block once, independent of the thread and draft.
var projectContext = "<project_context>\n<file path=\"guidance.md\">\n" + guidance + "\n</file>\n</project_context>"

type Service struct {
	Store *store.Store
	// Default serves members without their own credential; nil turns it off.
	Default     ai.Provider
	PreviewLink func(pageID, revisionID string) string
	WebSearch   func(context.Context, string) ([]ai.WebResult, error)
	Log         *slog.Logger
}

// ServeRun is called only by the trusted, authenticated web handler. It also
// acquires an owner-scoped run lock and reads the draft through the store.
// provider is the member's own credential, labelled by source in the usage
// log; nil selects the default provider.
func (s Service) ServeRun(w http.ResponseWriter, r *http.Request, u store.User, t store.Thread, provider ai.Provider, source string) {
	prompt, query, screenshot, err := readPrompt(w, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if screenshot != nil && !ai.ScreenshotSource(source) {
		http.Error(w, "Screenshot attachments require your own OpenAI or Anthropic API key.", http.StatusPreconditionFailed)
		return
	}
	if query != "" && s.WebSearch == nil {
		http.Error(w, "Public web search is not configured on this Cave server.", http.StatusPreconditionFailed)
		return
	}
	own := provider != nil
	if !own {
		provider, source = s.Default, "demo"
	}
	if provider == nil {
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
	focus, manual := compactCommand(prompt)
	if manual && (query != "" || screenshot != nil) {
		http.Error(w, "Send /fullcompact without search or a screenshot.", http.StatusBadRequest)
		return
	}
	state, err := s.Store.ChatContext(ctx, t.ID, u.ID)
	if err != nil {
		s.preflightError(w, "load chat context", err)
		return
	}
	history, more, err := s.Store.ContextMessages(ctx, t.ID, state.SummarizedThrough, ai.MaxContextMessages, ai.MaxContextBytes-chatHeadroom)
	if err != nil {
		s.preflightError(w, "load live chat history", err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	stream := eventStream{w: w, controller: http.NewResponseController(w)}
	metered := meter{Provider: provider, record: func(usage ai.Usage) error {
		return s.recordUsage(ctx, stream, t, u.ID, source, usage)
	}}
	compacted := false
	if manual || more || shouldCompact(state, modelHistory(state, history, prompt)) {
		if len(history) > 0 {
			if err := stream.compaction("start"); err != nil {
				return
			}
			state, err = s.compactHistory(ctx, t, u, state, history, more, focus, metered)
			if err != nil {
				s.logger().Warn("chat compaction failed", "thread", t.ID, "source", source, "kind", fmt.Sprintf("%T", err))
				message := "Could not compact this chat. Your transcript and previous context are unchanged."
				if errors.Is(err, errCompactIncomplete) {
					message = errCompactIncomplete.Error()
				} else if detail := credentialRunError(err); detail != runError(nil) {
					message += " " + detail
				}
				_ = stream.send("error", map[string]string{"message": message})
				return
			}
			history, compacted = nil, true
			if err := stream.compaction("done"); err != nil {
				return
			}
		} else if manual {
			if err := stream.compaction("empty"); err != nil {
				return
			}
		}
		if manual {
			_ = stream.send("done", struct{}{})
			return
		}
	}
	preflight := func(step string, err error) {
		if compacted {
			s.logger().Warn("chat could not start after compaction", "step", step, "kind", fmt.Sprintf("%T", err))
			_ = stream.send("error", map[string]string{"message": "Chat could not start. Try again."})
		} else {
			s.preflightError(w, step, err)
		}
	}
	d, err := s.Store.GetDraft(ctx, t.PageID, u.ID)
	if err != nil {
		preflight("load draft", err)
		return
	}
	rev, err := s.Store.Revision(ctx, d.PageID, d.HeadID)
	if err != nil {
		preflight("load draft revision", err)
		return
	}
	images, err := s.Store.RevisionImagePaths(ctx, d.PageID, d.HeadID)
	if err != nil {
		preflight("load draft images", err)
		return
	}
	page, err := s.Store.GetPage(ctx, d.PageID)
	if err != nil {
		preflight("load page context", err)
		return
	}
	pageContext := &ai.PageContext{Title: page.Title, About: page.About, Datasets: []string{"page"}}
	switch {
	case page.HasProjectBoard():
		pageContext.Datasets = append(pageContext.Datasets, "projects", "members")
		pageContext.Projects, pageContext.MoreProjects, err = s.Store.PublicProjectTitles(ctx, d.PageID)
	case page.Kind == "personal":
		pageContext.Datasets = append(pageContext.Datasets, "bookmarks")
		var profile store.Profile
		profile, err = s.Store.PublicProfile(ctx, page.OwnerID)
		pageContext.Title, pageContext.About = profile.DisplayAlias(), profile.AboutMe
	case page.Slug == store.ForumSlug:
		pageContext.Datasets = append(pageContext.Datasets, "forum-posts")
	}
	if err != nil {
		preflight("load public page data", err)
		return
	}
	if err := s.Store.AppendMessage(ctx, t.ID, "user", prompt); err != nil {
		preflight("save prompt", err)
		return
	}
	messages := modelHistory(state, history, prompt, images...)
	if err := stream.send("ready", struct{}{}); err != nil {
		return
	}
	link := func(pageID, revisionID string) string {
		if s.PreviewLink == nil {
			return ""
		}
		return s.PreviewLink(pageID, revisionID)
	}
	first := true
	commit := func(files map[string]string) error {
		next, err := s.Store.CommitAIEdit(ctx, d, files, first)
		if err != nil {
			return err
		}
		first = false
		d.HeadID = next.ID
		u := link(next.PageID, next.ID)
		return stream.send("preview_updated", struct {
			URL        string `json:"url"`
			RevisionID string `json:"revision_id"`
		}{u, next.ID})
	}
	var peakInput int64
	runMeter := meter{Provider: provider, record: func(usage ai.Usage) error {
		peakInput = max(peakInput, usage.Input)
		return s.recordUsage(ctx, stream, t, u.ID, source, usage)
	}}
	options := ai.RunOptions{
		ProjectContext: projectContext, PromptCacheKey: t.ID,
		Images: images, Page: pageContext, Screenshot: screenshot,
		Activity: func(activity ai.Activity) error { return stream.send("activity", activity) },
	}
	if query != "" {
		options.WebSearch = func(ctx context.Context) ([]ai.WebResult, error) {
			if err := s.Store.ReserveWebSearch(ctx, u.ID); err != nil {
				if errors.Is(err, store.ErrWebSearchLimit) {
					return nil, store.ErrWebSearchLimit
				}
				s.logger().Warn("web search quota unavailable", "thread", t.ID)
				return nil, errors.New("web search quota is unavailable")
			}
			return s.WebSearch(ctx, query)
		}
	}
	var visible strings.Builder
	_, err = ai.Run(ctx, runMeter, messages, rev.Files, commit, func(text string) error {
		if err := stream.send("text_delta", struct {
			Text string `json:"text"`
		}{text}); err != nil {
			return err
		}
		visible.WriteString(text)
		return nil
	}, options)
	if peakInput > 0 && ctx.Err() == nil {
		if saveErr := s.Store.RecordContextInput(ctx, t.ID, u.ID, state.SummarizedThrough, peakInput); saveErr != nil {
			s.logger().Warn("chat context usage was not recorded", "thread", t.ID, "kind", fmt.Sprintf("%T", saveErr))
		}
	}
	if text := visible.String(); ctx.Err() == nil && strings.TrimSpace(text) != "" {
		if err != nil {
			text += "\n\n[Run interrupted.]"
		}
		// Persist delivered text while the thread lock is still held, including
		// text from a run that stopped after a tool or provider error.
		err = errors.Join(err, s.Store.AppendMessage(ctx, t.ID, "assistant", strings.ReplaceAll(text, "\x00", "\uFFFD")))
	}
	if err != nil {
		if r.Context().Err() == nil {
			message := runError(err)
			if own {
				message = credentialRunError(err)
				// Do not log arbitrary upstream errors for user credentials.
				s.logger().Warn("chat run failed", "thread", t.ID, "source", source, "message", message)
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

// meter reports the usage of every model call, including failed ones that
// still consumed tokens.
type meter struct {
	ai.Provider
	record func(ai.Usage) error
}

func (m meter) Turn(ctx context.Context, req ai.Request) (ai.Turn, error) {
	turn, err := m.Provider.Turn(ctx, req)
	if turn.Usage != nil {
		err = errors.Join(err, m.record(*turn.Usage))
	}
	return turn, err
}

type usageEvent struct {
	Input        int64 `json:"input"`
	Cached       int64 `json:"cached"`
	Output       int64 `json:"output"`
	ThreadInput  int64 `json:"thread_input"`
	ThreadOutput int64 `json:"thread_output"`
}

// recordUsage logs a call even if the client left; tokens were spent either way.
func (s Service) recordUsage(ctx context.Context, stream eventStream, t store.Thread, userID, source string, usage ai.Usage) error {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	event := usageEvent{Input: usage.Input, Cached: usage.CacheRead, Output: usage.Output}
	err := s.Store.RecordUsage(save, t.ID, userID, store.AIUsage{Source: source, Model: usage.Model,
		Input: usage.Input, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite, Output: usage.Output})
	if err != nil {
		s.logger().Warn("AI usage was not recorded", "thread", t.ID, "source", source, "error", err)
		return err
	}
	if totals, err := s.Store.ThreadUsage(save, t.ID); err == nil {
		event.ThreadInput, event.ThreadOutput = totals.Input, totals.Output
	}
	if ctx.Err() == nil {
		_ = stream.send("usage", event)
	}
	return nil
}

func readPrompt(w http.ResponseWriter, r *http.Request) (string, string, *ai.Screenshot, error) {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 544<<10))
	d.DisallowUnknownFields()
	var body struct {
		Prompt     string `json:"prompt"`
		WebQuery   string `json:"web_query"`
		Screenshot string `json:"screenshot"`
	}
	invalid := errors.New("Enter a valid prompt of up to 4000 characters.")
	if err := d.Decode(&body); err != nil {
		return "", "", nil, invalid
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return "", "", nil, invalid
	}
	p, query := strings.TrimSpace(body.Prompt), strings.TrimSpace(body.WebQuery)
	if p == "" || strings.ContainsRune(p, 0) || utf8.RuneCountInString(p) > maxPrompt {
		return "", "", nil, invalid
	}
	if query != "" && !ai.PublicQuery(query) {
		return "", "", nil, errors.New("Enter short public search keywords, not a URL.")
	}
	screenshot, err := ai.ParseScreenshot(body.Screenshot)
	return p, query, screenshot, err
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
	case errors.Is(err, store.ErrCapReached):
		return "You’ve used this week’s shared account tokens. Ask a root admin to raise your cap, or add your own credential in AI settings."
	case errors.Is(err, ai.ErrSearchSkipped):
		return "The AI did not run your requested web search."
	case errors.Is(err, store.ErrConflict):
		return "A run is active or the draft changed. Reload the editor and try again."
	case errors.Is(err, context.DeadlineExceeded):
		return "The run timed out. Any saved changes are still in your draft."
	default:
		return "Chat could not finish. Any saved changes are still in your draft."
	}
}

func credentialRunError(err error) string {
	if errors.Is(err, ai.ErrCredentialUnreadable) {
		return "Your saved AI credential could not be read. Replace or remove it in AI settings."
	}
	if errors.Is(err, ai.ErrCredentialChanged) {
		return "Your AI credential changed or expired. Reload and check AI settings on your homepage."
	}
	var status *ai.HTTPStatusError
	if errors.As(err, &status) {
		switch status.Code {
		case http.StatusUnauthorized:
			return "The AI provider rejected your API key or token. Check AI settings on your homepage."
		case http.StatusPaymentRequired, http.StatusTooManyRequests:
			return "The AI provider rejected the request. Check your plan or API usage limits before trying again."
		case http.StatusForbidden, http.StatusNotFound:
			return "The AI provider did not grant access to the model. Check your plan or API project permissions."
		}
	}
	return runError(err)
}

type eventStream struct {
	w          http.ResponseWriter
	controller *http.ResponseController
}

func (s eventStream) compaction(state string) error {
	return s.send("compaction", map[string]string{"state": state})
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

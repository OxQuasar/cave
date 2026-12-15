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
	Store    *store.Store
	Runs     *Runs
	Lifetime context.Context // Cancelled on app shutdown; nil uses a background context.
	// Default serves members without their own credential; nil turns it off.
	Default     ai.Provider
	PreviewLink func(pageID, revisionID string) string
	WebSearch   func(context.Context, string) ([]ai.WebResult, error)
	Log         *slog.Logger
}

type draftAuthorityKey struct{}

type draftAuthority func(context.Context, func() error) error

// WithDraftAuthority supplies the authenticated browser's guard for explicit draft actions.
func WithDraftAuthority(r *http.Request, guard func(context.Context, func() error) error) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), draftAuthorityKey{}, draftAuthority(guard)))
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
		w.Header().Set("X-Cave-Run-Rejected", "1")
		http.Error(w, "No AI provider is configured for this chat.", http.StatusServiceUnavailable)
		return
	}
	focus, manual := compactCommand(prompt)
	if manual && (query != "" || screenshot != nil) {
		http.Error(w, "Send /fullcompact without search or a screenshot.", http.StatusBadRequest)
		return
	}
	id := r.Header.Get("X-Cave-Run-ID")
	resumable := id != "" && s.Runs != nil
	parent := r.Context()
	if resumable {
		// The run and its lock survive the viewer's connection, but not app shutdown.
		parent = s.Lifetime
		if parent == nil {
			parent = context.Background()
		}
	}
	work, cancelWork := context.WithTimeout(parent, runTimeout)
	release, err := s.Store.HoldThread(work, t.ID, u.ID)
	if err != nil {
		cancelWork()
		s.preflightError(w, "lock thread", err)
		return
	}
	authorize, _ := r.Context().Value(draftAuthorityKey{}).(draftAuthority)
	if !resumable {
		defer cancelWork()
		defer release()
		s.run(work, u, t, provider, source, own, prompt, query, screenshot, focus, manual, authorize, &httpStream{w: w})
		return
	}
	replay, status := s.Runs.begin(id, t, u)
	if status != 0 {
		release()
		cancelWork()
		w.Header().Set("X-Cave-Run-Rejected", "1")
		http.Error(w, "This chat run could not be started.", status)
		return
	}
	go func() {
		defer cancelWork()
		defer s.Runs.finish(id, replay)
		defer release()
		defer func() {
			if recover() != nil {
				s.logger().Error("chat run panicked", "thread", t.ID)
			}
		}()
		s.run(work, u, t, provider, source, own, prompt, query, screenshot, focus, manual, authorize, replay)
	}()
	replay.watch(w, r.Context(), 0)
}

func (s Service) run(ctx context.Context, u store.User, t store.Thread, provider ai.Provider, source string, own bool,
	prompt, query string, screenshot *ai.Screenshot, focus string, manual bool, authorize draftAuthority, stream eventStream) {
	preflight := func(step string, err error) {
		if direct, ok := stream.(*httpStream); ok && !direct.started {
			s.preflightError(direct.w, step, err)
			return
		}
		s.logger().Warn("chat could not start", "step", step, "kind", fmt.Sprintf("%T", err))
		_ = stream.send("error", map[string]string{"message": runError(err)})
	}
	state, err := s.Store.ChatContext(ctx, t.ID, u.ID)
	if err != nil {
		preflight("load chat context", err)
		return
	}
	history, more, err := s.Store.ContextMessages(ctx, t.ID, state.SummarizedThrough, ai.MaxContextMessages, ai.MaxContextBytes-chatHeadroom)
	if err != nil {
		preflight("load live chat history", err)
		return
	}
	var cumNew int64
	metered := meter{Provider: provider, record: func(usage ai.Usage) error {
		// Usage.Input includes both cache reads and cache writes; only reads
		// are excluded from Nous's per-send fresh input counter.
		cumNew += max(0, usage.Input-usage.CacheRead)
		return s.recordUsage(ctx, stream, t, u.ID, source, usage, cumNew)
	}}
	if manual || more || shouldCompact(state, modelHistory(state, history, prompt)) {
		if len(history) > 0 {
			if err := sendCompaction(stream, "start"); err != nil {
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
			history = nil
			if err := sendCompaction(stream, "done"); err != nil {
				return
			}
		} else if manual {
			if err := sendCompaction(stream, "empty"); err != nil {
				return
			}
		}
		if manual {
			_ = stream.send("done", struct{}{})
			return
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
	case page.IsCommunity():
		pageContext.Datasets = append(pageContext.Datasets, "members")
	case page.Kind == "personal":
		pageContext.Datasets = append(pageContext.Datasets, "bookmarks")
		var profile store.Profile
		profile, err = s.Store.PublicProfile(ctx, page.OwnerID)
		pageContext.Title, pageContext.About = profile.DisplayAlias(), profile.AboutMe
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
		return metered.record(usage)
	}}
	options := ai.RunOptions{
		ProjectContext: projectContext, PromptCacheKey: t.ID,
		Images: images, Page: pageContext, Screenshot: screenshot,
		Activity: func(activity ai.Activity) error { return stream.send("activity", activity) },
	}
	if authorize != nil {
		options.SaveDraft = func(ctx context.Context) error {
			err := authorize(ctx, func() error {
				saved, err := s.Store.SaveDraftCheckpoint(ctx, d)
				if err == nil {
					d = saved
					first = true
				}
				return err
			})
			if err != nil {
				return errors.New("Could not save this revision. The draft is unchanged, already saved, or no longer current.")
			}
			return stream.send("draft_saved", map[string]string{"base_id": d.BaseID, "revision_id": d.HeadID, "saved_id": d.SavedID})
		}
		if page.IsCommunity() {
			options.PrepareSubmission = func(ctx context.Context) error {
				err := authorize(ctx, func() error {
					_, err := s.Store.CheckDraftSubmission(ctx, d)
					return err
				})
				if err != nil {
					return errors.New("Could not prepare submission. There are no current changes to submit, or the draft changed.")
				}
				return stream.send("submission_ready", map[string]string{"base_id": d.BaseID, "revision_id": d.HeadID})
			}
		}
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
		err = errors.Join(err, s.Store.AppendMessage(ctx, t.ID, "assistant", strings.ReplaceAll(text, "\x00", "\uFFFD")))
	}
	err = errors.Join(err, ctx.Err())
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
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
	Input  int64 `json:"input"`
	Cached int64 `json:"cached"`
	CumNew int64 `json:"cum_new"`
	Output int64 `json:"output"`
}

// recordUsage logs a call even if the client left; tokens were spent either way.
func (s Service) recordUsage(ctx context.Context, stream eventStream, t store.Thread, userID, source string, usage ai.Usage, cumNew int64) error {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	event := usageEvent{Input: usage.Input, Cached: usage.CacheRead, CumNew: cumNew, Output: usage.Output}
	err := s.Store.RecordUsage(save, t.ID, userID, store.AIUsage{Source: source, Model: usage.Model,
		Input: usage.Input, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite, Output: usage.Output, RunNew: &cumNew})
	if err != nil {
		s.logger().Warn("AI usage was not recorded", "thread", t.ID, "source", source, "error", err)
		return err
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
	w.Header().Set("X-Cave-Run-Rejected", "1")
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

type eventStream interface {
	send(name string, body any) error
}

func sendCompaction(s eventStream, state string) error {
	return s.send("compaction", map[string]string{"state": state})
}

func setStreamHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
}

type httpStream struct {
	w       http.ResponseWriter
	started bool
}

func (s *httpStream) send(name string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	setStreamHeaders(s.w)
	s.started = true
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, payload); err != nil {
		return err
	}
	return http.NewResponseController(s.w).Flush()
}

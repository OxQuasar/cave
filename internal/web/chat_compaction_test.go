package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/store"
)

func TestFullCompactionPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin, owner = "https://cave.example", "compact@cave.test"
	now := time.Now().UTC()
	cookie, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetRootAdmins(ctx, []string{owner}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLogin(ctx, owner, []byte(owner), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	u, err := st.ConsumeLogin(ctx, []byte(owner), hash, nil, now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, page.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := st.GetDraft(ctx, page.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMessage(ctx, thread.ID, "user", "Original design instruction"); err != nil {
		t.Fatal(err)
	}

	const summary = "Build the design; retain the original layout."
	const guide = `<file path="guidance.md">`
	var summaries, edits int
	var summaryFailure string
	wantFocus, wantSummary, wantOriginal := false, false, true
	var input int64 = 200_000
	svc := chatrun.Service{Store: st, Default: turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
		var text strings.Builder
		for _, m := range req.Messages {
			text.WriteString(m.Content + "\n")
		}
		modelInput := text.String()
		if len(req.Tools) == 0 {
			summaries++
			if req.Screenshot != nil || req.MaxOutput == 0 || req.ProjectContext != "" || strings.Contains(modelInput, guide) {
				t.Error("compaction received editing-only capabilities or reference files")
			}
			if strings.Contains(modelInput, "Keep the layout") != wantFocus || strings.Contains(modelInput, "Original design instruction") != wantOriginal || strings.Contains(modelInput, summary) != wantSummary || strings.Contains(modelInput, "Automatic next prompt") {
				t.Errorf("wrong summary input: %q", modelInput)
			}
			switch summaryFailure {
			case "error":
				return ai.Turn{}, errors.New("fixture summary failure")
			case "refusal":
				return ai.Turn{Text: "I cannot summarize this conversation.", Refused: true, Usage: &ai.Usage{Input: 200, Output: 9}}, nil
			}
			return ai.Turn{Text: summary, Usage: &ai.Usage{Input: 200, CacheRead: 50, CacheWrite: 100, Output: 12}}, nil
		}
		edits++
		if strings.Count(req.ProjectContext, guide) != 1 || !strings.Contains(req.ProjectContext, "cave.data.list") || req.PromptCacheKey != thread.ID {
			t.Error("missing stable system file context or per-chat cache key")
		}
		if strings.Contains(modelInput, guide) || strings.Contains(modelInput, summary) != wantSummary || strings.Contains(modelInput, "Original design instruction") != wantOriginal || strings.Contains(modelInput, "/fullcompact") {
			t.Errorf("wrong editing context: %q", modelInput)
		}
		return ai.Turn{Text: "Fixture reply", Usage: &ai.Usage{Input: input, Output: 3}}, nil
	})}
	h := New(st, Config{AppURL: origin, Chat: svc.ServeRun, DefaultAIProfile: "fake"})
	send := func(prompt string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"prompt": prompt})
		r := httptest.NewRequest(http.MethodPost, origin+threadPath(thread.ID)+"/run", strings.NewReader(string(body)))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	contextState := func() store.ChatContext {
		t.Helper()
		state, err := st.ChatContext(ctx, thread.ID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	if stream := send("Ordinary first prompt"); strings.Contains(stream, "event: compaction") || !strings.Contains(stream, "event: done") || contextState().Input != 200_000 {
		t.Fatalf("ordinary run did not record the 200k trigger: %s", stream)
	}
	before := contextState()
	for _, summaryFailure = range []string{"error", "refusal"} {
		if stream := send("Automatic next prompt"); !strings.Contains(stream, "previous context are unchanged") || strings.Contains(stream, "event: ready") || contextState() != before {
			t.Fatalf("failed automatic compaction (%s) altered context or accepted the prompt: %s", summaryFailure, stream)
		}
	}
	summaryFailure, wantFocus = "", true
	if stream := send("/fullcompact Keep the layout"); !strings.Contains(stream, `{"state":"done"}`) || strings.Contains(stream, "event: ready") || strings.Contains(stream, "event: text_delta") || edits != 1 {
		t.Fatalf("manual compaction invoked editing or did not finish: %s", stream)
	}
	checkpoint := contextState()
	if checkpoint.Summary != summary || checkpoint.SummarizedThrough == 0 || checkpoint.Input != 0 {
		t.Fatalf("checkpoint not installed or measurement not reset: %+v", checkpoint)
	}
	if stream := send("/fullcompact"); !strings.Contains(stream, `{"state":"empty"}`) || summaries != 3 {
		t.Fatalf("already compacted chat billed for another summary: %s", stream)
	}
	wantFocus, wantSummary, wantOriginal = false, true, false
	if stream := send("After manual"); strings.Contains(stream, "event: compaction") || edits != 2 ||
		!strings.Contains(stream, `{"input":200000,"cached":0,"cum_new":200000}`) {
		t.Fatalf("first continuation did not use the checkpoint and reset cumnew: %s", stream)
	}
	input = 300
	if stream := send("Automatic next prompt"); !strings.Contains(stream, `{"state":"done"}`) || !strings.Contains(stream, "event: ready") || edits != 3 || summaries != 4 ||
		!strings.Contains(stream, `{"input":200,"cached":50,"cum_new":150}`) || !strings.Contains(stream, `{"input":300,"cached":0,"cum_new":450}`) {
		t.Fatalf("automatic compaction and the follow-up call did not share one cumnew counter: %s", stream)
	}
	if got := contextState(); got.SummarizedThrough <= checkpoint.SummarizedThrough || got.Input != 300 {
		t.Fatalf("automatic checkpoint or post-compaction token measurement not installed: %+v", got)
	}
	messages, err := st.Messages(ctx, thread.ID)
	if err != nil || len(messages) != 7 || messages[0].Content != "Original design instruction" || messages[5].Content != "Automatic next prompt" {
		t.Fatalf("commands, summary or a failed prompt leaked into the transcript: %v, %v", messages, err)
	}
	if after, err := st.GetDraft(ctx, page.ID, u.ID); err != nil || after.HeadID != draft.HeadID {
		t.Fatalf("compaction edited the draft: %v, %v", after, err)
	}
	if usage, err := st.ThreadUsage(ctx, thread.ID); err != nil || usage.Calls != 6 || usage.Input != 400_900 {
		t.Fatalf("valid summary calls were not metered with ordinary calls: %+v, %v", usage, err)
	}
}

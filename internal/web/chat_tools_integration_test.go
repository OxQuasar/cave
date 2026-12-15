package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/store"
)

func TestChatDraftActionsPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const email = "chat-actions@cave.test"
	if err := st.SetRootAdmins(ctx, []string{email}); err != nil {
		t.Fatal(err)
	}
	if err := st.Seed(ctx, email); err != nil {
		t.Fatal(err)
	}
	cookie, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://cave.example"
	var round int
	svc := chatrun.Service{Store: st, Default: turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
		round++
		var save, submit bool
		for _, tool := range req.Tools {
			save = save || tool.Name == "save_draft"
			submit = submit || tool.Name == "submit_for_review"
		}
		if !save || !submit {
			t.Fatal("community chat did not offer the two actions")
		}
		makeCall := func(name, input string) ai.ToolCall {
			return ai.ToolCall{ID: fmt.Sprint(round) + name, Name: name, Input: []byte(input)}
		}
		edit := makeCall("apply", `{"changes":[{"op":"write","path":"index.html","content":"<p>For review</p>"}]}`)
		switch round {
		case 1: // Mixed batches must not run any action or edit.
			return ai.Turn{Calls: []ai.ToolCall{edit, makeCall("submit_for_review", `{}`)}}, nil
		case 2:
			return ai.Turn{Calls: []ai.ToolCall{edit}}, nil
		case 3:
			return ai.Turn{Calls: []ai.ToolCall{makeCall("save_draft", `{}`)}}, nil
		case 4:
			return ai.Turn{Calls: []ai.ToolCall{makeCall("submit_for_review", `{}`)}}, nil
		default:
			return ai.Turn{Text: "Please confirm in Cave."}, nil
		}
	})}
	h := New(st, Config{AppURL: origin, DefaultAIProfile: "fake", Chat: svc.ServeRun})
	r := httptest.NewRequest(http.MethodPost, origin+threadPath(thread.ID)+"/run", strings.NewReader(`{"prompt":"Save and prepare my changes for review"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	stream := w.Body.String()
	if w.Code != 200 || strings.Count(stream, "event: preview_updated") != 1 || !strings.Contains(stream, "event: draft_saved") || strings.Count(stream, "event: submission_ready") != 1 {
		t.Fatalf("unexpected actions: %d %s", w.Code, stream)
	}
	d, err := st.GetDraft(ctx, p.ID, u.ID)
	if err != nil || d.SavedID != d.HeadID || d.SavedID == p.LiveID || d.CanUndoAI {
		t.Fatalf("chat did not checkpoint its exact revision: %+v, %v", d, err)
	}
	if proposals, err := st.Proposals(ctx, p.ID); err != nil || len(proposals) != 0 {
		t.Fatalf("model prepared a public proposal without browser confirmation: %v", err)
	}
}

func TestChatToolsAndUndoPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const email = "chat-test@cave.test"
	if err := st.SetRootAdmins(ctx, []string{email}); err != nil {
		t.Fatal(err)
	}
	cookie, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://cave.example"
	const keyword = "public linux resources"
	const prompt = "Keep this prompt private"
	rounds, searches := 0, 0
	svc := chatrun.Service{Store: st, Default: turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
		rounds++
		switch rounds {
		case 1, 2:
			calls := []ai.ToolCall{{ID: fmt.Sprint(rounds), Name: "apply", Input: []byte(fmt.Sprintf(`{"changes":[{"op":"write","path":"index.html","content":"step %d"}]}`, rounds))}}
			if rounds == 1 {
				calls = append([]ai.ToolCall{{ID: "search", Name: "web_search", Input: []byte(`{}`)}}, calls...)
			}
			return ai.Turn{Calls: calls}, nil
		default:
			return ai.Turn{Text: "Done."}, nil
		}
	}), WebSearch: func(_ context.Context, query string) ([]ai.WebResult, error) {
		searches++
		if query != keyword {
			t.Fatalf("web search got %q instead of explicit public keywords", query)
		}
		return []ai.WebResult{{Title: "Linux docs", URL: "https://example.test/"}}, nil
	}}
	h := New(st, Config{AppURL: origin, DefaultAIProfile: "fake", Chat: svc.ServeRun, WebSearchEnabled: true})
	post := func(path, contentType, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", contentType)
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("POST %s: got %d, want %d\n%s", path, w.Code, want, w.Body.String())
		}
		return w
	}
	run := threadPath(thread.ID) + "/run"
	post(run, "application/json", `{"prompt":"test","web_query":"https://example.test/"}`, 400)
	stream := post(run, "application/json", `{"prompt":"`+prompt+`","web_query":"`+keyword+`"}`, 200).Body.String()
	if searches != 1 || strings.Count(stream, "event: preview_updated") != 2 || !strings.Contains(stream, "event: activity") ||
		!strings.Contains(stream, `"tool":"web_search","state":"done","count":1`) || !strings.Contains(stream, "event: done") {
		t.Fatalf("unexpected stream: %s", stream)
	}
	messages, err := st.Messages(ctx, thread.ID)
	if err != nil || len(messages) != 2 || messages[0].Content != prompt || messages[1].Content != "Done." {
		t.Fatalf("unexpected transcript: %+v, %v", messages, err)
	}
	d, err := st.GetDraft(ctx, p.ID, u.ID)
	if err != nil || d.BaseID != p.LiveID || d.HeadID == p.LiveID || !d.CanUndoAI {
		t.Fatalf("draft after edits: %+v, %v", d, err)
	}
	action := "/pages/" + p.ID + "/draft/undo?from=home"
	form := url.Values{"base_id": {d.BaseID}, "head_id": {d.BaseID}, "thread_id": {thread.ID}}
	post(action, "application/x-www-form-urlencoded", form.Encode(), 409)
	form.Set("head_id", d.HeadID)
	out := post(action, "application/x-www-form-urlencoded", form.Encode(), 303)
	if !strings.Contains(out.Header().Get("Location"), "notice=undone") {
		t.Fatal("undo did not return to the editor with a notice")
	}
	d, err = st.GetDraft(ctx, p.ID, u.ID)
	if err != nil || d.HeadID != p.LiveID || d.CanUndoAI {
		t.Fatalf("undo did not restore pre-run draft: %+v, %v", d, err)
	}
	preUndo := d
	// Even if Undo returns the head to the same revision, an in-flight run's
	// old snapshot must not be allowed to overwrite it.
	changed, err := st.CommitAIEdit(ctx, preUndo, map[string]string{"index.html": "intervening edit"}, true)
	if err != nil {
		t.Fatal(err)
	}
	form.Set("head_id", changed.ID)
	post(action, "application/x-www-form-urlencoded", form.Encode(), 303)
	if _, err := st.CommitAIEdit(ctx, preUndo, map[string]string{"index.html": "stale edit"}, false); err != store.ErrConflict {
		t.Fatalf("a stale run could edit after an intervening undo: %v", err)
	}
	live, err := st.GetPage(ctx, p.ID)
	if err != nil || live.LiveID != p.LiveID {
		t.Fatalf("undo changed published page: %+v, %v", live, err)
	}
	post(action, "application/x-www-form-urlencoded", form.Encode(), 409)
	for attempt := 2; attempt <= 10; attempt++ {
		if err := st.ReserveWebSearch(ctx, u.ID); err != nil {
			t.Fatalf("search quota attempt %d: %v", attempt, err)
		}
	}
	if err := st.ReserveWebSearch(ctx, u.ID); err != store.ErrWebSearchLimit {
		t.Fatalf("member limit was not enforced: %v", err)
	}
}

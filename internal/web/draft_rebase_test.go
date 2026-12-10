package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestDraftRebasePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const adminEmail = "rebase-admin@example.test"
	if err := st.SetRootAdmins(ctx, []string{adminEmail}); err != nil {
		t.Fatal(err)
	}
	if err := st.Seed(ctx, adminEmail); err != nil {
		t.Fatal(err)
	}
	login := func(email string) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		loginHash := []byte(email)
		if err := st.CreateLogin(ctx, email, loginHash, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, loginHash, hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Approved {
			if err := st.SubmitEntry(ctx, u.ID, "Merge tester", "Fixture", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return cookie, u
	}
	_, admin := login(adminEmail)
	cookie, member := login("rebase-member@example.test")
	other, clean := login("rebase-clean@example.test")
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	get := func(u store.User) store.Draft {
		t.Helper()
		d, err := st.GetDraft(ctx, p.ID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	edit := func(u store.User, files map[string]string) store.Draft {
		t.Helper()
		if _, err := st.CommitAIEdit(ctx, get(u), files, true); err != nil {
			t.Fatal(err)
		}
		return get(u)
	}
	submit := func(d store.Draft) store.Proposal {
		t.Helper()
		pr, err := st.Submit(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return pr
	}
	get(clean)
	private := edit(member, map[string]string{"index.html": "<h1>Draft version</h1>", "draft-only.txt": "private work"})
	if err := st.UploadDraftImage(ctx, private, "image/gif", []byte("GIF89a draft")); err != nil {
		t.Fatal(err)
	}
	private = get(member)
	pinned := submit(private)
	latest := edit(admin, map[string]string{"index.html": "<h1>Live version</h1>", "live-only.css": "main{color:teal}"})
	if err := st.UploadDraftImage(ctx, latest, "image/gif", []byte("GIF89a live")); err != nil {
		t.Fatal(err)
	}
	latest = get(admin)
	pr := submit(latest)
	if err := st.Decide(ctx, p.ID, pr.ID, admin.ID, pr.CandidateID, true); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.User{admin, clean} {
		if d := get(u); d.BaseID != latest.HeadID || d.HeadID != latest.HeadID {
			t.Fatal("unchanged or exact published draft did not fast-forward")
		}
	}
	const origin, previews = "https://cave.example", "https://preview.example"
	const resolution = "<h1>Combined version</h1>"
	pv, err := preview.New(st, origin, previews, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := New(st, Config{AppURL: origin, PreviewURL: previews, PreviewLink: pv.Link, CandidateLink: pv.CandidateLink, providerFor: func(c aiCredential) ai.Provider {
		return turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
			calls++
			if len(req.Tools) != 0 || len(req.Messages) < 2 || !strings.Contains(req.System, "three-way") {
				t.Fatal("missing rebase-only context")
			}
			data := req.Messages[0].Content
			for _, marker := range []string{"Base", "Draft version", "Live version", "draft-only.txt", "live-only.css", "Hacker House"} {
				if !strings.Contains(data, marker) {
					t.Fatalf("missing rebase context %q", marker)
				}
			}
			if strings.Contains(data, "private work") {
				t.Fatal("AI received another file's contents")
			}
			answer := mergeAnswer{Reply: "The headings overlap. Both other edits will be kept."}
			if calls == 2 {
				if len(req.Messages) != 4 || req.Messages[1].Content != "What changed?" || req.Messages[2].Content != answer.Reply || req.Messages[3].Content != "Keep both please" {
					t.Fatal("follow-up did not include the conversation")
				}
				code := resolution
				answer.Text = &code
			}
			text, _ := json.Marshal(answer)
			return ai.Turn{Text: string(text), Usage: &ai.Usage{Model: "fixture", Input: 1300, CacheRead: 1000, Output: 50}}, nil
		})
	}})
	request := func(method, path, session, selection string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Cave-AI-Selection", selection)
		if form.Get("action") == "preview" || form.Get("action") == "frames" {
			r.Header.Set("Accept", "application/json")
		}
		if session != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %.250s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	path := "/pages/" + p.ID + "/draft/rebase"
	form := url.Values{"base_id": {private.BaseID}, "head_id": {private.HeadID}, "live_id": {latest.HeadID}}
	request("POST", path, "", "", form, 401)
	setup := request("POST", path, cookie, "", form, 200).Body.String()
	for _, marker := range []string{"Suggest with AI", `data-mode="setup"`, "No AI Selected, Please Set Key Or Pair Agent", "/shared/hacker-house?panel=settings&amp;view=draft"} {
		if !strings.Contains(setup, marker) {
			t.Errorf("rebase without a key is missing %q", marker)
		}
	}
	form.Set("action", "chat-status")
	assertMode := func(want string) {
		t.Helper()
		var state rebaseChatState
		r := request("POST", path, cookie, "", form, 200)
		if err := json.Unmarshal(r.Body.Bytes(), &state); err != nil || state.Mode != want {
			t.Fatalf("rebase chat mode = %q, want %q (%v)", state.Mode, want, err)
		}
	}
	pair, token := []byte("rebase pairing fixture"), []byte("rebase agent fixture")
	if err := st.PairAgent(ctx, p.ID, member.ID, pair); err != nil {
		t.Fatal(err)
	}
	assertMode("setup") // An unused pairing code does not connect an agent.
	if err := st.ExchangeAgent(ctx, pair, token); err != nil {
		t.Fatal(err)
	}
	assertMode("paired")
	request("POST", openAIKeyPath, cookie, "", url.Values{"api_key": {"sk-proj-fixture-rebase-key"}}, 303)
	assertMode("chat")
	form.Del("action")
	conflict := request("POST", path, cookie, "", form, 200).Body.String()
	if !strings.Contains(conflict, "Suggest with AI") || !strings.Contains(conflict, "Keep published version") || strings.Contains(conflict, "Draft version&lt;/h1&gt;") || strings.Count(conflict, `sandbox="allow-scripts"`) != 3 {
		t.Fatal("missing read-only compare frames or raw source was rendered")
	}
	form.Set("action", "frames")
	request("POST", path, other, "", form, 409)
	frames := request("POST", path, cookie, "", form, 200).Body.String()
	if !strings.Contains(frames, private.HeadID) || !strings.Contains(frames, latest.HeadID) {
		t.Fatal("comparison did not pin the two revisions")
	}
	form.Set("action", "apply")
	request("POST", path, cookie, "", form, 422)
	_, selection, _ := strings.Cut(conflict, `data-ai-selection="`)
	selection, _, _ = strings.Cut(selection, `"`)
	form.Set("action", "suggest")
	form.Set("file", "0")
	form.Set("prompt", "What changed?")
	request("POST", path, cookie, "wrong-selection", form, 412)
	var answer mergeAnswer
	r := request("POST", path, cookie, selection, form, 200)
	if err := json.Unmarshal(r.Body.Bytes(), &answer); err != nil || answer.Text != nil || answer.Reply == "" || answer.ThreadID == "" {
		t.Fatalf("unexpected first reply: %+v %v", answer, err)
	}
	form.Set("thread_id", answer.ThreadID)
	form.Set("prompt", "Keep both please")
	history, _ := json.Marshal([]map[string]string{{"role": "user", "content": "What changed?"}, {"role": "assistant", "content": answer.Reply}})
	form.Set("history", string(history))
	r = request("POST", path, cookie, selection, form, 200)
	if err := json.Unmarshal(r.Body.Bytes(), &answer); err != nil || answer.Text == nil || *answer.Text != resolution || calls != 2 {
		t.Fatalf("unexpected follow-up reply: %+v %v", answer, err)
	}
	if usage, err := st.ThreadUsage(ctx, answer.ThreadID); err != nil || usage.Calls != 2 || usage.Input != 2600 {
		t.Fatal("merge assistance was not metered", err)
	}
	form.Del("prompt")
	form.Del("history")
	form.Del("file")
	form.Set("action", "preview")
	form.Set("choice-0", "edit")
	form.Set("text-0", *answer.Text)
	var result map[string]string
	r = request("POST", path, cookie, "", form, 200)
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || !strings.HasPrefix(result["url"], previews+"/merge/") || result["receipt"] == "" {
		t.Fatalf("combined preview URL missing: %v", err)
	}
	getPreview := func(link string) string {
		t.Helper()
		w := httptest.NewRecorder()
		path, _ := strings.CutPrefix(link, previews)
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("preview status: %d", w.Code)
		}
		return w.Body.String()
	}
	if got := getPreview(result["url"]); got != resolution {
		t.Fatal("combined preview did not render chosen resolution", got)
	}
	for id, body := range map[string]string{private.HeadID: "GIF89a draft", latest.HeadID: "GIF89a live"} {
		paths, err := st.RevisionImagePaths(ctx, p.ID, id)
		if err != nil || len(paths) != 1 || getPreview(strings.TrimSuffix(result["url"], "index.html")+paths[0]) != body {
			t.Fatal("combined preview lost an authorized upload", err)
		}
	}
	if d := get(member); d.HeadID != private.HeadID || d.BaseID != private.BaseID {
		t.Fatal("chat or preview changed the draft")
	}
	form.Set("action", "apply")
	request("POST", path, cookie, "", form, 422)
	form.Set("receipt", result["receipt"])
	form.Set("text-0", "<h1>Not previewed</h1>")
	request("POST", path, cookie, "", form, 422)
	form.Set("text-0", *answer.Text)
	request("POST", path, cookie, "", form, 303)
	request("POST", path, cookie, "", form, 409)
	d := get(member)
	if d.BaseID != latest.HeadID || d.HeadID == private.HeadID || d.CanUndoAI {
		t.Fatal("rebased draft pointers incorrect")
	}
	rev, err := st.Revision(ctx, p.ID, d.HeadID)
	if err != nil || rev.Files["index.html"] != resolution || rev.Files["draft-only.txt"] == "" || rev.Files["live-only.css"] == "" {
		t.Fatalf("merged files = %+v (%v)", rev, err)
	}
	paths, err := st.RevisionImagePaths(ctx, p.ID, d.HeadID)
	if err != nil || len(paths) != 2 {
		t.Fatal("rebase lost revision images", err)
	}
	if got, err := st.ReviewProposal(ctx, p.ID, pinned.ID); err != nil || got.CandidateID != private.HeadID || got.BaseID != private.BaseID || got.Status != "pending" {
		t.Fatal("rebase changed a pinned proposal", err)
	}
	if got, err := st.GetPage(ctx, p.ID); err != nil || got.LiveID != latest.HeadID {
		t.Fatal("rebase changed publication", err)
	}
	updated := submit(d)
	if updated.ID != pinned.ID || updated.BaseID != latest.HeadID || updated.CandidateID != d.HeadID {
		t.Fatalf("explicit resubmission did not update the same proposal after rebase: %+v", updated)
	}
	// The next publication only changes a separate file. No manual choices or
	// provider calls should be needed to fold it into the member's draft.
	upstream := edit(admin, map[string]string{"index.html": "<h1>Live version</h1>", "live-only.css": "main{color:blue}"})
	next := submit(upstream)
	if err := st.Decide(ctx, p.ID, next.ID, admin.ID, next.CandidateID, true); err != nil {
		t.Fatal(err)
	}
	form = url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "live_id": {latest.HeadID}}
	request("POST", path, cookie, "", form, 409)
	form.Set("live_id", upstream.HeadID)
	request("POST", path, cookie, "", form, 303)
	d = get(member)
	rev, err = st.Revision(ctx, p.ID, d.HeadID)
	if err != nil || d.BaseID != upstream.HeadID || rev.Files["index.html"] != resolution || rev.Files["live-only.css"] != "main{color:blue}" || calls != 2 {
		t.Fatal("clean rebase did not preserve both sides", err)
	}
}

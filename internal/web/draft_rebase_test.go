package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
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
	_, clean := login("rebase-clean@example.test")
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
	if err := st.Decide(ctx, p.ID, pr.ID, admin.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.User{admin, clean} {
		if d := get(u); d.BaseID != latest.HeadID || d.HeadID != latest.HeadID {
			t.Fatal("unchanged or exact published draft did not fast-forward")
		}
	}
	const origin = "https://cave.example"
	const resolution = "<h1>Combined version</h1>"
	calls := 0
	h := New(st, Config{AppURL: origin, providerFor: func(c aiCredential) ai.Provider {
		return turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
			calls++
			if len(req.Tools) != 0 || len(req.Messages) != 1 || !strings.Contains(req.Messages[0].Content, "Draft version") || !strings.Contains(req.Messages[0].Content, "Live version") || strings.Contains(req.Messages[0].Content, "private work") {
				t.Fatal("AI should only receive the conflict's three versions")
			}
			text, _ := json.Marshal(map[string]string{"text": resolution})
			return ai.Turn{Text: string(text), Usage: &ai.Usage{Model: "fixture", Input: 1300, CacheRead: 1000, Output: 50}}, nil
		})
	}})
	request := func(method, path, session, selection string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Cave-AI-Selection", selection)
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
	request("POST", openAIKeyPath, cookie, "", url.Values{"api_key": {"sk-proj-fixture-rebase-key"}}, 303)
	path := "/pages/" + p.ID + "/draft/rebase"
	form := url.Values{"base_id": {private.BaseID}, "head_id": {private.HeadID}, "live_id": {latest.HeadID}}
	request("POST", path, "", "", form, 401)
	conflict := request("POST", path, cookie, "", form, 200).Body.String()
	if !strings.Contains(conflict, "Suggest with AI") || !strings.Contains(conflict, "Keep live version") || !strings.Contains(conflict, "&lt;h1&gt;Draft version&lt;/h1&gt;") {
		t.Fatal("conflict UI missing")
	}
	form.Set("action", "apply")
	request("POST", path, cookie, "", form, 422)
	_, selection, _ := strings.Cut(conflict, `data-ai-selection="`)
	selection, _, _ = strings.Cut(selection, `"`)
	form.Set("action", "suggest")
	form.Set("file", "0")
	request("POST", path, cookie, "wrong-selection", form, 412)
	r := request("POST", path, cookie, selection, form, 200)
	var answer struct {
		Text     string `json:"text"`
		ThreadID string `json:"thread_id"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &answer); err != nil || answer.Text != resolution || answer.ThreadID == "" || calls != 1 {
		t.Fatalf("unexpected AI result: %+v %v", answer, err)
	}
	if d := get(member); d.HeadID != private.HeadID || d.BaseID != private.BaseID {
		t.Fatal("suggestion changed the draft")
	}
	if usage, err := st.ThreadUsage(ctx, answer.ThreadID); err != nil || usage.Calls != 1 || usage.Input != 1300 {
		t.Fatal("merge assistance was not metered", err)
	}
	form.Set("action", "apply")
	form.Set("thread_id", answer.ThreadID)
	form.Set("choice-0", "edit")
	form.Set("text-0", answer.Text)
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
	// The next publication only changes a separate file. No manual choices or
	// provider calls should be needed to fold it into the member's draft.
	upstream := edit(admin, map[string]string{"index.html": "<h1>Live version</h1>", "live-only.css": "main{color:blue}"})
	next := submit(upstream)
	if err := st.Decide(ctx, p.ID, next.ID, admin.ID, true); err != nil {
		t.Fatal(err)
	}
	form = url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "live_id": {latest.HeadID}}
	request("POST", path, cookie, "", form, 409)
	form.Set("live_id", upstream.HeadID)
	request("POST", path, cookie, "", form, 303)
	d = get(member)
	rev, err = st.Revision(ctx, p.ID, d.HeadID)
	if err != nil || d.BaseID != upstream.HeadID || rev.Files["index.html"] != resolution || rev.Files["live-only.css"] != "main{color:blue}" || calls != 1 {
		t.Fatal("clean rebase did not preserve both sides", err)
	}
}

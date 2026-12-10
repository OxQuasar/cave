package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestSharedDraftCheckpointPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const adminEmail, origin = "checkpoint-admin@example.test", "https://cave.example"
	if err := st.Seed(ctx, adminEmail); err != nil {
		t.Fatal(err)
	}
	login := func(email, alias string) (store.User, string) {
		t.Helper()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Approved {
			if err := submitFixtureEntry(ctx, st, u.ID, alias, "Fixture", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return u, token
	}
	admin, adminToken := login(adminEmail, "Admin")
	member, token := login("checkpoint-member@example.test", "Member")
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin})
	path := "/pages/" + p.ID + "/draft/"
	request := func(method, target, session string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+target, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, target, w.Code, want, w.Body.String())
		}
		return w
	}
	get := func(u store.User) store.Draft {
		t.Helper()
		d, err := st.GetDraft(ctx, p.ID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	edit := func(u store.User, name, text string) store.Draft {
		t.Helper()
		d := get(u)
		r, err := st.Revision(ctx, p.ID, d.HeadID)
		if err != nil {
			t.Fatal(err)
		}
		r.Files[name] = text
		if _, err := st.CommitAIEdit(ctx, d, r.Files, true); err != nil {
			t.Fatal(err)
		}
		return get(u)
	}
	fields := func(d store.Draft, published string) url.Values {
		return url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "saved_id": {d.SavedID}, "published_id": {published}}
	}
	cancel := func(d store.Draft, published, notice string) {
		t.Helper()
		loc := request("POST", path+"cancel", token, fields(d, published), 303).Header().Get("Location")
		if !strings.Contains(loc, "notice="+notice) {
			t.Fatalf("unexpected cancel redirect: %s", loc)
		}
	}
	discard := edit(member, "local.txt", "Discard without saving")
	cancel(discard, p.LiveID, "cancelled-to-public")
	if d := get(member); d.HeadID != p.LiveID || d.SavedID != "" || d.CanUndoAI {
		t.Fatalf("cancel without a checkpoint did not reset the draft: %+v", d)
	}

	first := edit(member, "local.txt", "Private checkpoint")
	form := fields(first, p.LiveID)
	request("POST", path+"apply", "", form, 401)
	request("POST", path+"apply", adminToken, form, 404) // No admin draft to save, and a member's IDs do not select their draft.
	request("POST", path+"apply", token, form, 303)
	if d := get(member); d.SavedID != first.HeadID || d.BaseID != p.LiveID || d.CanUndoAI {
		t.Fatalf("save changed the merge base or did not clear undo: %+v", d)
	}
	if proposals, err := st.Proposals(ctx, p.ID); err != nil || len(proposals) != 0 {
		t.Fatalf("private save created a proposal: %v %v", proposals, err)
	}
	body := request("GET", draftPath(p, ""), token, nil, 200).Body.String()
	for _, marker := range []string{"Save privately", "Cancel changes", "Submit for review", `data-saved-revision="` + first.HeadID + `"`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("draft editor missing %q", marker)
		}
	}
	if body := request("GET", sharedPath(p.Slug), "", nil, 200).Body.String(); strings.Contains(body, first.HeadID) {
		t.Fatal("private revision leaked into the published page")
	}

	second := edit(member, "local.txt", "Submitted draft")
	proposal, err := st.Submit(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	current := edit(member, "local.txt", "Unsubmitted edit")
	request("POST", path+"apply", token, fields(second, p.LiveID), 409)
	form = fields(current, p.LiveID)
	form.Set("saved_id", "")
	request("POST", path+"cancel", token, form, 409) // The stale tab never saw the save.

	upstream := edit(admin, "upstream.txt", "New published work")
	published, err := st.Submit(ctx, upstream)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Decide(ctx, p.ID, published.ID, admin.ID, published.CandidateID, true); err != nil {
		t.Fatal(err)
	}
	request("POST", path+"cancel", token, fields(current, p.LiveID), 409)
	if _, err := st.RebaseDraft(ctx, current, upstream.HeadID, true, nil); err != nil {
		t.Fatal(err)
	}
	current = get(member)
	cancel(current, upstream.HeadID, "cancelled-to-save")
	saved := get(member)
	if saved.HeadID != first.HeadID || saved.BaseID != first.BaseID || saved.CanUndoAI {
		t.Fatalf("restoring an older checkpoint lost its original merge base: %+v", saved)
	}
	request("POST", path+"submit", token, fields(saved, upstream.HeadID), 409)
	request("POST", path+"cancel", token, fields(current, upstream.HeadID), 409)
	cancel(saved, upstream.HeadID, "cancelled-to-public")
	clean := get(member)
	if clean.HeadID != upstream.HeadID || clean.BaseID != upstream.HeadID || clean.SavedID != first.HeadID {
		t.Fatalf("second cancel did not restore the newest published version and keep the private save: %+v", clean)
	}
	request("POST", path+"cancel", token, fields(clean, upstream.HeadID), 409)
	if got, err := st.ReviewProposal(ctx, p.ID, proposal.ID); err != nil || got.CandidateID != second.HeadID || got.Status != "pending" {
		t.Fatalf("save or cancel changed a submitted proposal: %+v %v", got, err)
	}
	if page, err := st.GetPage(ctx, p.ID); err != nil || page.LiveID != upstream.HeadID {
		t.Fatalf("save or cancel changed the published revision: %+v %v", page, err)
	}
}

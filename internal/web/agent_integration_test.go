package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

func TestCommunityPairingPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin = "https://cave.example"
	const board = "/shared/hacker-house"
	const adminEmail = "agent-admin@example.test"
	if err := st.Seed(ctx, adminEmail); err != nil {
		t.Fatal(err)
	}
	login := func(email string, approve bool) (string, string) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Approved && approve {
			if err := submitFixtureEntry(ctx, st, u.ID, "Pairing fixture", "Fixture", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return cookie, u.ID
	}
	admin, _ := login(adminEmail, true)
	alice, aliceID := login("agent-alice@example.test", true)
	bob, bobID := login("agent-bob@example.test", true)
	pending, _ := login("agent-pending@example.test", false)
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin})
	call := func(method, path, cookie, token string, payload any, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, nil)
		switch body := payload.(type) {
		case url.Values:
			r = httptest.NewRequest(method, origin+path, strings.NewReader(body.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		case nil:
		default:
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = httptest.NewRequest(method, origin+path, bytes.NewReader(data))
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("Origin", origin)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		var rw http.ResponseWriter = w
		if strings.Contains(path, "/agent/events?") {
			streamCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			r = r.WithContext(streamCtx)
			rw = &stopAfterFlush{w, cancel}
		}
		h.ServeHTTP(rw, r)
		if w.Code != want {
			body := w.Body.String()
			t.Fatalf("%s %s: got %d, want %d: %.512s", method, path, w.Code, want, body)
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder, out any) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(page, cookie string) (string, string) {
		t.Helper()
		var result map[string]string
		decode(call("POST", page+"/agent/pair", cookie, "", nil, 200), &result)
		return result["code"], result["connection_id"]
	}
	exchange := func(code string, want int) string {
		t.Helper()
		w := call("POST", "/api/agent/exchange", "", "", map[string]string{"code": code}, want)
		if want != 200 {
			return ""
		}
		var result map[string]string
		decode(w, &result)
		return result["token"]
	}
	call("POST", board+"/agent/pair", "", "", nil, 401)
	call("POST", board+"/agent/pair", pending, "", nil, 403)
	call("POST", "/shared/forum/agent/pair", alice, "", nil, 404)
	if body := call("GET", board+"?view=draft", alice, "", nil, 200).Body.String(); !strings.Contains(body, `data-agent-events="`+board+`/agent/events"`) || !strings.Contains(body, `data-agent-path="`+board+`/agent"`) {
		t.Fatal("member's board does not point pairing and preview to the community")
	}
	personalCode, _ := issue(personalPath, alice)
	personal := exchange(personalCode, 200)
	first, firstID := issue(board, alice)
	second, secondID := issue(board, alice)
	a, another := exchange(first, 200), exchange(second, 200)
	exchange(first, 401) // Single-use, despite the resulting grant having no expiry.
	bobCode, _ := issue(board, bob)
	b := exchange(bobCode, 200)
	const status = "/api/agent/status"
	call("GET", status, alice, "", nil, 401) // Browser sign-in is not a bearer.
	call("GET", status, "", "invalid", nil, 401)
	personalPage, err := st.PersonalPage(ctx, aliceID)
	if err != nil {
		t.Fatal(err)
	}
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	state := func(pageID, ownerID, token string) (sql.NullTime, int, int) {
		t.Helper()
		var expiresAt sql.NullTime
		var drafts, events int
		if err := db.QueryRowContext(ctx, `SELECT expires_at,
			(SELECT count(*) FROM drafts WHERE page_id=$1 AND user_id=$2),
			(SELECT count(*) FROM agent_events WHERE page_id=$1 AND user_id=$2)
			FROM agent_connections WHERE token_hash=$3`, pageID, ownerID, tokenHash(token)).
			Scan(&expiresAt, &drafts, &events); err != nil {
			t.Fatal(err)
		}
		return expiresAt, drafts, events
	}
	for _, tc := range []struct{ token, path, pageID, ownerID string }{
		{a, board, p.ID, aliceID}, {another, board, p.ID, aliceID}, {b, board, p.ID, bobID}, {personal, personalPath, personalPage.ID, aliceID},
	} {
		expiresAt, drafts, events := state(tc.pageID, tc.ownerID, tc.token)
		w := call("GET", status, "", tc.token, nil, 200)
		var got map[string]any
		decode(w, &got)
		if w.Header().Get("Cache-Control") != "private, no-store" || len(got) != 4 ||
			got["page_path"] != tc.path || got["page_id"] != tc.pageID || got["draft_owner_id"] != tc.ownerID ||
			got["expires_at"] != nil || expiresAt.Valid {
			t.Fatalf("wrong scope, expiry, or cache policy for %s", tc.path)
		}
		if after, draftCount, eventCount := state(tc.pageID, tc.ownerID, tc.token); after.Valid || draftCount != drafts || eventCount != events {
			t.Fatal("pairing status changed access or created a draft or edit event")
		}
	}
	body := call("GET", board+"?view=draft&panel=settings", alice, "", nil, 200).Body.String()
	for _, id := range []string{firstID, secondID} {
		if !revisionID(id) || !strings.Contains(body, `action="`+board+`/agent/disconnect/`+id+`"`) {
			t.Fatal("settings did not show a disconnect action for both pairings")
		}
	}
	const messages = "/api/agent/messages"
	const finish = "/api/agent/finish"
	const turn = "ce9386bf-4719-4df0-a424-704604dab370"
	prompt := map[string]string{"turn_id": turn, "prompt": "Update the community draft"}
	var from store.AgentSnapshot
	decode(call("POST", messages, "", a, prompt, 200), &from)
	const ownedTurn = "ce9386bf-4719-4df0-a424-704604dab372"
	call("POST", messages, "", a, map[string]string{"turn_id": ownedTurn, "prompt": "Another edit"}, 200)
	call("POST", messages, "", another, prompt, 409)
	call("POST", finish, "", another, map[string]any{"turn_id": turn, "revision_id": from.RevisionID, "failed": true}, 200)
	// A sibling grant or second member cannot finish another grant's turn, even with its IDs.
	files := map[string]string{"index.html": "<h1>Private paired draft</h1>"}
	files["bundle.js"] = strings.Repeat(" ", draft.MaxBytes-len(files["index.html"])-len("index.html")-len("bundle.js"))
	edit := map[string]any{"turn_id": turn, "revision_id": from.RevisionID, "files": files}
	call("POST", finish, "", another, edit, 409)
	call("POST", finish, "", b, edit, 409)
	call("POST", finish, "", personal, edit, 409)
	files["bundle.js"] += " "
	call("POST", finish, "", a, edit, 400)
	files["bundle.js"] = files["bundle.js"][:len(files["bundle.js"])-1]
	var saved map[string]string
	decode(call("POST", finish, "", a, edit, 200), &saved)
	if saved["revision_id"] == from.RevisionID {
		t.Fatal("paired edit did not advance the draft")
	}
	rebase := map[string]string{"turn_id": ownedTurn}
	call("POST", "/api/agent/rebase", "", another, rebase, 409)
	call("POST", "/api/agent/rebase", "", a, rebase, 200)
	var other store.AgentSnapshot
	decode(call("POST", messages, "", b, prompt, 200), &other) // Same turn ID is scoped to Bob.
	if other.RevisionID != p.LiveID || other.Files["index.html"] == files["index.html"] {
		t.Fatal("second member saw the private paired edit")
	}
	stream := board + "/agent/events?after=0"
	if body := call("GET", stream, alice, "", nil, 200).Body.String(); !strings.Contains(body, saved["revision_id"]) || !strings.Contains(body, `"kind":"draft_updated"`) {
		t.Fatal("paired edit did not reach the right browser stream")
	}
	if body := call("GET", stream, bob, "", nil, 200).Body.String(); strings.Contains(body, saved["revision_id"]) || strings.Contains(body, "draft_updated") {
		t.Fatal("paired edit leaked onto another member's stream")
	}
	if got, err := st.GetPage(ctx, p.ID); err != nil || got.LiveID != p.LiveID {
		t.Fatalf("agent changed the live page: %v", err)
	}
	if got, err := st.GetDraft(ctx, p.ID, bobID); err != nil || got.HeadID != p.LiveID {
		t.Fatalf("agent changed another member's draft: %v", err)
	}
	call("POST", board+"/agent/disconnect/"+firstID, bob, "", nil, 404)
	call("POST", personalPath+"/agent/disconnect/"+firstID, alice, "", nil, 404)
	call("GET", status, "", a, nil, 200)
	if w := call("POST", board+"/agent/disconnect/"+firstID, alice, "", nil, 303); w.Header().Get("Location") != board+"?view=draft&panel=settings" {
		t.Fatal("disconnect did not return to community AI settings")
	}
	call("GET", status, "", a, nil, 401)
	call("POST", messages, "", a, prompt, 401)
	call("GET", status, "", another, nil, 200)
	pendingCode, _ := issue(board, alice)
	call("POST", board+"/agent/disconnect", alice, "", nil, 303)
	call("GET", status, "", another, nil, 401)
	exchange(pendingCode, 401)
	call("POST", messages, "", personal, prompt, 200)
	call("POST", messages, "", b, prompt, 200)

	d, err := st.GetDraft(ctx, p.ID, aliceID)
	if err != nil || d.HeadID != saved["revision_id"] {
		t.Fatalf("paired edit is not the current member draft: %v", err)
	}
	form := url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}}
	call("POST", "/pages/"+p.ID+"/draft/submit?from=board", alice, "", form, 303)
	proposals, err := st.Proposals(ctx, p.ID)
	if err != nil || len(proposals) != 1 || proposals[0].CandidateID != d.HeadID {
		t.Fatalf("agent's edit was not submitted as an exact proposal: %v", err)
	}
	decision := reviewPath(p.ID) + "/" + proposals[0].ID
	reviewForm := url.Values{"decision": {"approve"}, "candidate_id": {d.HeadID}}
	call("POST", decision, alice, "", reviewForm, 403)
	call("POST", decision, admin, "", reviewForm, 303)
	if got, err := st.GetPage(ctx, p.ID); err != nil || got.LiveID != d.HeadID {
		t.Fatalf("admin did not publish the exact paired draft: %v", err)
	}
	var replay store.AgentSnapshot
	decode(call("POST", messages, "", b, prompt, 200), &replay)
	if replay.RevisionID != other.RevisionID {
		t.Fatal("publication changed the snapshot of an already registered turn")
	}
	var next store.AgentSnapshot
	decode(call("POST", messages, "", b, map[string]string{"turn_id": "ce9386bf-4719-4df0-a424-704604dab371", "prompt": "Edit latest draft"}, 200), &next)
	if next.RevisionID != d.HeadID {
		t.Fatal("new paired turn did not follow live for the untouched draft")
	}
	expiredCode, expiredID := issue(board, bob)
	if _, err := db.ExecContext(ctx, `UPDATE agent_connections SET expires_at=now()-interval '1 second' WHERE id=$1`, expiredID); err != nil {
		t.Fatal(err)
	}
	exchange(expiredCode, 401)
	legacyExpiry := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	if _, err := db.ExecContext(ctx, `UPDATE agent_connections SET expires_at=$2 WHERE token_hash=$1`, tokenHash(b), legacyExpiry); err != nil {
		t.Fatal(err)
	}
	var legacy map[string]string
	decode(call("GET", status, "", b, nil, 200), &legacy)
	if legacy["expires_at"] != legacyExpiry.Format(time.RFC3339) {
		t.Fatal("status did not preserve the older grant's expiry")
	}
	call("GET", board+"?view=draft&panel=settings", bob, "", nil, 200)
	if _, err := db.ExecContext(ctx, `UPDATE agent_connections SET expires_at=now()-interval '1 second' WHERE token_hash=$1`, tokenHash(b)); err != nil {
		t.Fatal(err)
	}
	call("GET", status, "", b, nil, 401)
}

type stopAfterFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *stopAfterFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}

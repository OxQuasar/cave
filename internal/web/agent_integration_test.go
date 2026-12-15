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
	admin, adminID := login(adminEmail, true)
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

	const control = "data-agent-allow-submit-and-publish"
	allow := url.Values{"allow_submit_and_publish": {"yes"}}
	call("POST", board+"/agent/pair", admin, "", url.Values{"allow_approve": {"yes"}}, 400) // An old settings page cannot grant a wider scope.
	call("POST", board+"/agent/pair", alice, "", allow, 403)
	call("POST", personalPath+"/agent/pair", admin, "", allow, 403)
	ordinaryCode, _ := issue(board, admin)
	ordinary := exchange(ordinaryCode, 200)
	legacyCode, legacyID := issue(board, admin)
	// Recreate the approval-only flags retained by migration v45.
	if _, err := db.ExecContext(ctx, `UPDATE agent_connections SET allow_approve=true WHERE id=$1`, legacyID); err != nil {
		t.Fatal(err)
	}
	legacyApprover := exchange(legacyCode, 200)
	var elevated map[string]string
	decode(call("POST", board+"/agent/pair", admin, "", allow, 200), &elevated)
	publisher := exchange(elevated["code"], 200)
	checkPermissions := func(token string, canSubmit, canApprove bool) {
		t.Helper()
		var desc map[string]any
		decode(call("GET", status, "", token, nil, 200), &desc)
		if (desc["can_submit_proposals"] == true) != canSubmit || (desc["can_approve_own_proposals"] == true) != canApprove {
			t.Fatal("pairing status reports incorrect permissions")
		}
	}
	checkPermissions(publisher, true, true)
	checkPermissions(legacyApprover, false, true)
	checkPermissions(ordinary, false, false)
	if body := call("GET", board+"?view=draft&panel=settings", admin, "", nil, 200).Body.String(); strings.Count(body, control) != 1 || !strings.Contains(body, `type="checkbox" `+control) || !strings.Contains(body, "Can submit and publish your changes") || !strings.Contains(body, "no direct submission") {
		t.Fatal("community admin did not see one opt-in and the current scope of each pairing")
	}
	if body := call("GET", board+"?view=draft&panel=settings", alice, "", nil, 200).Body.String(); strings.Contains(body, control) {
		t.Fatal("non-admin saw the permission control")
	}
	makeCandidate := func(ownerID, content string) store.Draft {
		t.Helper()
		d, err := st.GetDraft(ctx, p.ID, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		rev, err := st.CommitAIEdit(ctx, d, map[string]string{"index.html": content}, true)
		if err != nil {
			t.Fatal(err)
		}
		d.HeadID = rev.ID
		return d
	}
	otherDraft := makeCandidate(bobID, "Another member's proposal")
	otherProposal, err := st.Submit(ctx, otherDraft)
	if err != nil {
		t.Fatal(err)
	}
	const approve = "/api/agent/approve"
	const submit = "/api/agent/submit"
	call("POST", approve, "", publisher, map[string]string{"proposal_id": otherProposal.ID, "candidate_id": otherProposal.CandidateID}, 403)
	call("POST", submit, "", publisher, map[string]string{"revision_id": otherProposal.CandidateID}, 409)
	ours := makeCandidate(adminID, "An admin's paired proposal")
	withRevision := map[string]string{"revision_id": ours.HeadID}
	call("POST", submit, admin, "", withRevision, 401)
	for _, token := range []string{ordinary, legacyApprover, personal} {
		call("POST", submit, "", token, withRevision, 403)
	}
	call("POST", "/api/agent/save", "", ordinary, withRevision, 200)
	if saved, err := st.GetDraft(ctx, p.ID, adminID); err != nil || saved.SavedID != ours.HeadID {
		t.Fatalf("agent did not save the draft privately: %v", err)
	}
	var prepared map[string]string
	decode(call("POST", "/api/agent/prepare-submission", "", ordinary, withRevision, 200), &prepared)
	confirm, err := url.Parse(prepared["confirmation_url"])
	if err != nil || confirm.Host != "cave.example" || confirm.Query().Get("head_id") != ours.HeadID {
		t.Fatal("missing exact-revision confirmation link")
	}
	call("GET", confirm.RequestURI(), alice, "", nil, 403)
	call("GET", confirm.RequestURI(), admin, "", nil, 200)
	if proposals, err := st.Proposals(ctx, p.ID); err != nil || len(proposals) != 2 {
		t.Fatalf("preparing or opening a confirmation made a proposal: %v", err)
	}
	call("POST", confirm.Path, "", ordinary, confirm.Query(), 401)
	result := call("POST", confirm.Path, admin, "", confirm.Query(), 303)
	proposalID := strings.TrimPrefix(result.Header().Get("Location"), reviewPath(p.ID)+"/")
	if !revisionID(proposalID) {
		t.Fatal("confirmation did not return the proposal URL")
	}
	call("POST", "/api/agent/prepare-submission", "", ordinary, withRevision, 409)
	decisionData := map[string]string{"proposal_id": proposalID, "candidate_id": ours.HeadID}
	call("POST", approve, "", ordinary, decisionData, 403)
	call("POST", approve, "", publisher, map[string]string{"proposal_id": proposalID, "candidate_id": otherProposal.CandidateID}, 409)
	if _, err := db.ExecContext(ctx, `DELETE FROM page_admins WHERE page_id=$1 AND user_id=$2`, p.ID, adminID); err != nil {
		t.Fatal(err)
	}
	call("POST", approve, "", publisher, decisionData, 403)
	call("POST", submit, "", publisher, withRevision, 403)
	checkPermissions(publisher, false, false)
	if _, err := db.ExecContext(ctx, `INSERT INTO page_admins (page_id,user_id) VALUES ($1,$2)`, p.ID, adminID); err != nil {
		t.Fatal(err)
	}
	newer := makeCandidate(adminID, "A newer draft against the former live page")
	call("POST", submit, "", publisher, withRevision, 409) // Newer working head, even though this proposal is pending.
	call("POST", approve, "", legacyApprover, decisionData, 200)
	call("POST", submit, "", publisher, map[string]string{"revision_id": newer.HeadID}, 409) // Exact head, stale base.
	if live, err := st.GetPage(ctx, p.ID); err != nil || live.LiveID != ours.HeadID {
		t.Fatalf("legacy approval did not publish its exact reviewed candidate: %v", err)
	}
	if _, err := st.RestartDraft(ctx, p.ID, adminID, newer.HeadID); err != nil {
		t.Fatal(err)
	}

	auto := makeCandidate(adminID, "A proposal submitted directly by a paired agent")
	withRevision = map[string]string{"revision_id": auto.HeadID}
	var submitted, repeated map[string]string
	decode(call("POST", submit, "", publisher, withRevision, 200), &submitted)
	id := submitted["proposal_id"]
	if !revisionID(id) || submitted["candidate_id"] != auto.HeadID || submitted["status"] != "pending" || submitted["proposal_url"] != origin+reviewPath(p.ID)+"/"+id {
		t.Fatal("direct submission did not identify the exact pending proposal")
	}
	decode(call("POST", submit, "", publisher, withRevision, 200), &repeated)
	if repeated["proposal_id"] != id || repeated["candidate_id"] != auto.HeadID {
		t.Fatal("retry did not return the same pending proposal")
	}
	if live, err := st.GetPage(ctx, p.ID); err != nil || live.LiveID != ours.HeadID {
		t.Fatalf("direct submission changed the live page: %v", err)
	}
	decisionData = map[string]string{"proposal_id": id, "candidate_id": submitted["candidate_id"]}
	call("POST", approve, "", publisher, decisionData, 200)
	if live, err := st.GetPage(ctx, p.ID); err != nil || live.LiveID != auto.HeadID {
		t.Fatalf("direct approval did not publish the exact candidate: %v", err)
	}
	call("POST", board+"/agent/disconnect/"+elevated["connection_id"], admin, "", nil, 303)
	call("POST", approve, "", publisher, decisionData, 401)
	call("POST", submit, "", publisher, withRevision, 401)
}

type stopAfterFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *stopAfterFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}

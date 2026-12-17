package web

import (
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestAgentCommunityScopePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.Seed(ctx, ""))
	login := func(alias string) (string, string) {
		t.Helper()
		cookie, hash, err := newToken()
		must(err)
		u, err := openFixtureSession(ctx, st, alias+"@community-scope.test", hash, time.Now().UTC().Add(time.Hour))
		must(err)
		must(submitFixtureEntry(ctx, st, u.ID, alias, "Community scope fixture", "en", store.EntryOptions{}))
		return cookie, u.ID
	}
	admin, adminID := login("scope-founder")
	member, memberID := login("scope-member")
	files := map[string]string{"index.html": "<h1>Published</h1>"}
	root, err := st.CreateCommunity(ctx, adminID, "Scope Library", "Scope fixtures", files)
	must(err)
	shelf, err := st.CreateSubpage(ctx, root.ID, adminID, store.SubpageSpec{Name: "Shelf"}, files)
	must(err)
	book, err := st.CreateSubpage(ctx, shelf.ID, adminID, store.SubpageSpec{Name: "Book"}, files)
	must(err)
	other, err := st.GetPageBySlug(ctx, "hacker-house")
	must(err)

	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin})
	call := func(method, path, cookie, token string, payload any, want int) *httptest.ResponseRecorder {
		t.Helper()
		var body, media string
		switch v := payload.(type) {
		case nil:
		case url.Values:
			body, media = v.Encode(), "application/x-www-form-urlencoded"
		default:
			data, err := json.Marshal(v)
			must(err)
			body, media = string(data), "application/json"
		}
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", media)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %.500s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	read := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var got map[string]any
		must(json.Unmarshal(w.Body.Bytes(), &got))
		return got
	}
	pair := func(p store.Page, cookie string, form url.Values) (string, string) {
		t.Helper()
		result := read(call("POST", pagePath(p)+"/agent/pair", cookie, "", form, 200))
		code := result["code"].(string)
		if form.Get("scope") == "community" {
			suffix, prefixed := strings.CutPrefix(code, communityAgentPrefix)
			if !prefixed || tokenHash(code) != nil {
				t.Fatal("a legacy parser accepted the community pairing code")
			}
			call("POST", "/api/agent/exchange", "", "", map[string]string{"code": suffix}, 401)
		}
		token := read(call("POST", "/api/agent/exchange", "", "", map[string]string{"code": code}, 200))["token"].(string)
		return token, result["connection_id"].(string)
	}
	form := url.Values{"scope": {"community"}}
	publishForm := url.Values{"scope": {"community"}, "allow_submit_and_publish": {"yes"}, "draft_owner_id": {adminID}}
	memberPublishForm := url.Values{"scope": {"community"}, "allow_submit_and_publish": {"yes"}, "draft_owner_id": {memberID}}
	pairPath := pagePath(book) + "/agent/pair"
	call("POST", pairPath, "", "", form, 401)
	call("POST", personalPath+"/agent/pair", admin, "", publishForm, 400)
	call("POST", pairPath, member, "", memberPublishForm, 403)
	call("POST", pairPath, admin, "", memberPublishForm, 409) // Settings rendered for a different account.
	call("POST", pairPath, admin, "", url.Values{"scope": {"community"}, "allow_submit_and_publish": {"yes"}}, 400)
	for _, invalid := range []url.Values{
		{"scope": {"community", "community"}}, {"scope": {"other"}},
		{"scope": {"community"}, "allow_submit_and_publish": {"yes", "yes"}},
		{"scope": {"community"}, "allow_submit_and_publish": {""}},
		{"scope": {"community"}, "allow_submit_and_publish": {"YES"}},
		{"scope": {"community"}, "allow_approve": {"yes"}},
		{"scope": {"community"}, "allow_submit": {"yes"}},
		{"scope": {"community"}, "allow_create_subpage": {"yes"}},
		{"scope": {"community"}, "allow_submit_and_publish": {"yes"}, "unexpected": {"yes"}},
	} {
		call("POST", pairPath, admin, "", invalid, 400)
		call("POST", pairPath, member, "", invalid, 400)
	}
	adminToken, grantID := pair(book, admin, form) // The descendant route anchors the same grant at the root.
	legacy, legacyID := pair(root, admin, nil)
	memberToken, _ := pair(root, member, form)
	connections, err := st.AgentConnections(ctx, root.ID, adminID)
	must(err)
	if len(connections) != 2 {
		t.Fatalf("expected both scopes on the root, got %+v", connections)
	}
	for _, c := range connections {
		community := c.ID == grantID
		if c.CommunityScope != community || c.AllowCreateSubpage != community || c.AllowApprove || c.AllowSubmit {
			t.Fatalf("unexpected issued flags: %+v", c)
		}
	}
	connections, err = st.AgentConnections(ctx, book.ID, adminID)
	must(err)
	if len(connections) != 0 {
		t.Fatal("community grant was stored on the child")
	}

	const status = "/api/agent/status"
	statusPath := func(id string) string { return status + "?page_id=" + id }
	describe := func(token string, p store.Page, owner string, canCreate bool) {
		t.Helper()
		var parent any
		if p.IsSubpage() {
			parent = p.ParentID
		}
		want := map[string]any{"scope": "community", "community_id": root.ID, "draft_owner_id": owner, "page_id": p.ID,
			"parent_page_id": parent, "page_path": pagePath(p), "can_create_subpages": canCreate, "expires_at": nil}
		if got := read(call("GET", statusPath(p.ID), "", token, nil, 200)); !maps.Equal(got, want) {
			t.Fatalf("status = %v, want %v", got, want)
		}
	}
	if suffix, prefixed := strings.CutPrefix(adminToken, communityAgentPrefix); !prefixed || tokenHash(adminToken) != nil {
		t.Fatal("a legacy parser accepted the community bearer")
	} else {
		call("GET", statusPath(root.ID), "", suffix, nil, 401)
	}
	call("GET", status, "", adminToken, nil, 400)
	describe(adminToken, root, adminID, true)
	describe(adminToken, book, adminID, true)
	describe(memberToken, book, memberID, false)
	const absent = "00000000-0000-4000-8000-000000000001"
	if wrong, missing := call("GET", statusPath(other.ID), "", adminToken, nil, 403), call("GET", statusPath(absent), "", adminToken, nil, 403); wrong.Body.String() != missing.Body.String() {
		t.Fatal("status distinguished an out-of-scope page from a missing page")
	}
	if exact := read(call("GET", status, "", legacy, nil, 200)); len(exact) != 4 || !maps.Equal(exact, read(call("GET", statusPath(root.ID), "", legacy, nil, 200))) {
		t.Fatalf("targeting the exact page changed legacy status: %v", exact)
	}
	call("GET", statusPath(book.ID), "", legacy, nil, 403)
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	var drafts, events int
	must(db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM drafts WHERE page_id=$1 OR page_id=$2),
		(SELECT count(*) FROM agent_events WHERE page_id=$1 OR page_id=$2)`, root.ID, book.ID).Scan(&drafts, &events))
	if drafts != 0 || events != 0 {
		t.Fatal("status initialized a draft or edit event")
	}
	must(st.SetCommunityOpenJoin(ctx, root.ID, adminID, true))
	must(st.SetCommunityMembership(ctx, root.ID, memberID, true))
	must(st.SetCommunityAdmin(ctx, root.ID, adminID, memberID, true))
	describe(memberToken, book, memberID, false) // Promotion doesn't expand an older grant.
	promotedToken, _ := pair(book, member, form)
	describe(promotedToken, book, memberID, true)
	must(st.SetCommunityAdmin(ctx, root.ID, adminID, memberID, false))
	describe(promotedToken, book, memberID, false)

	const messages, finish, rebase = "/api/agent/messages", "/api/agent/finish", "/api/agent/rebase"
	const save, prepare = "/api/agent/save", "/api/agent/prepare-submission"
	const turn, next = "00000000-0000-4000-8000-000000000101", "00000000-0000-4000-8000-000000000102"
	post := func(path, id string, body map[string]any, want int) *httptest.ResponseRecorder {
		t.Helper()
		body = maps.Clone(body)
		if id != "" {
			body["page_id"] = id
		}
		return call("POST", path, "", adminToken, body, want)
	}
	message := map[string]any{"turn_id": turn, "prompt": "Edit the book"}
	post(messages, "", message, 400)
	post(messages, "", map[string]any{"turn_id": turn, "prompt": "Edit the book", "page_id": nil}, 400)
	post(messages, book.ID, map[string]any{"turn_id": turn, "prompt": "Edit the book", "owner_id": memberID}, 400)
	post(messages, other.ID, message, 403)
	post(messages, absent, message, 403)
	initial := read(post(messages, book.ID, message, 200))
	if initial["revision_id"] != book.LiveID {
		t.Fatal("message did not read the exact descendant")
	}
	post(messages, root.ID, message, 409)
	post(messages, book.ID, map[string]any{"turn_id": next, "prompt": "Start a second edit"}, 200)
	rebaseIn := map[string]any{"turn_id": next}
	finishIn := map[string]any{"turn_id": turn, "revision_id": book.LiveID, "files": map[string]string{"index.html": "<h1>Private</h1>"}}
	failIn := map[string]any{"turn_id": next, "revision_id": book.LiveID, "failed": true}
	post(rebase, "", rebaseIn, 400)
	post(rebase, root.ID, rebaseIn, 409)
	post(finish, "", finishIn, 400)
	post(finish, root.ID, finishIn, 409)
	post(finish, "", failIn, 400)
	post(finish, root.ID, failIn, 409)
	head := read(post(finish, book.ID, finishIn, 200))["revision_id"]
	if head == book.LiveID || read(post(messages, book.ID, message, 200))["revision_id"] != book.LiveID || read(post(rebase, book.ID, rebaseIn, 200))["revision_id"] != head {
		t.Fatal("same-page replay or rebase lost the exact pinned revision")
	}
	post(finish, book.ID, failIn, 200)
	post(finish, book.ID, failIn, 200)
	must(db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM drafts WHERE page_id=$1),
		(SELECT count(*) FROM agent_events WHERE page_id=$1 OR (page_id=$2 AND turn_id=$3 AND kind='failed'))`, root.ID, book.ID, next).Scan(&drafts, &events))
	if drafts != 0 || events != 1 {
		t.Fatal("wrong-page attempts left state or failure was not idempotent")
	}

	revision := map[string]any{"revision_id": head}
	post(save, "", revision, 400)
	post(save, root.ID, revision, 409)
	post(save, book.ID, revision, 200)
	d, err := st.GetDraft(ctx, book.ID, adminID)
	must(err)
	if d.SavedID != head {
		t.Fatal("draft wasn't saved privately on the exact page")
	}
	post(prepare, "", revision, 400)
	post(prepare, root.ID, revision, 409)
	prepared := read(post(prepare, book.ID, revision, 200))
	confirm, err := url.Parse(prepared["confirmation_url"].(string))
	must(err)
	if prepared["status"] != "confirmation_required" || confirm.Path != submissionPath(book.ID) || confirm.Query().Get("owner_id") != adminID || confirm.Query().Get("head_id") != head {
		t.Fatalf("wrong confirmation: %v", prepared)
	}
	call("GET", confirm.RequestURI(), admin, "", nil, 200)
	call("GET", confirm.RequestURI(), member, "", nil, 403)
	call("POST", confirm.Path, "", adminToken, confirm.Query(), 401)
	post("/api/agent/submit", "", revision, 403)
	post("/api/agent/submit", book.ID, revision, 403)
	proposals, err := st.Proposals(ctx, book.ID)
	must(err)
	if len(proposals) != 0 {
		t.Fatal("preparing a submission wrote a proposal")
	}
	proposal, err := st.Submit(ctx, d)
	must(err)
	decision := map[string]any{"proposal_id": proposal.ID, "candidate_id": head}
	post("/api/agent/approve", "", decision, 403)
	post("/api/agent/approve", book.ID, decision, 403)
	current, err := st.GetPage(ctx, book.ID)
	must(err)
	if current.LiveID != book.LiveID {
		t.Fatal("community grant moved the public pin")
	}
	settings := func(path, cookie string) string {
		t.Helper()
		return call("GET", path, cookie, "", nil, 200).Body.String()
	}
	contains := func(body string, want ...string) {
		t.Helper()
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Fatalf("settings missing %q", text)
			}
		}
	}
	rootSettingsPath := draftPath(root, "") + "&panel=settings"
	childSettingsPath := draftPath(book, "") + "&panel=settings"
	rootHTML := settings(rootSettingsPath, admin)
	contains(rootHTML, `data-agent-origin="`+origin+`"`, `data-agent-community-id="`+root.ID+`"`,
		`data-agent-page-id="`+root.ID+`"`, `data-agent-owner-id="`+adminID+`"`,
		`<code>`+grantID[:8]+`</code> · Community pairing`, `action="`+pagePath(root)+`/agent/disconnect/`+grantID+`"`,
		`<code>`+legacyID[:8]+`</code> · Exact-page pairing`)
	childExact, childExactID := pair(book, admin, url.Values{"allow_submit_and_publish": {"yes"}})
	childHTML := settings(childSettingsPath, admin)
	primary := `<button type="button" @click="authorizeCommunityAndCopy" :disabled="pairBusy">Pair community and copy</button>`
	const communityPublishControl = `<input type="checkbox" data-agent-community-allow-submit-and-publish :disabled="pairBusy" aria-describedby="agent-community-publish-scope">`
	contains(rootHTML, communityPublishControl)
	contains(childHTML, primary, communityPublishControl, `This includes first publication of your private subpages`,
		`data-agent-path="`+pagePath(book)+`/agent"`, `data-agent-page-id="`+book.ID+`"`,
		`data-agent-community-id="`+root.ID+`"`, `data-agent-owner-id="`+adminID+`"`,
		`href="`+editorPath(book.ID)+`">Exact page editor</a> · Page ID: <code>`+book.ID+`</code>`,
		`href="`+strings.ReplaceAll(rootSettingsPath, "&", "&amp;")+`">Manage community pairings on the main page</a>`,
		`action="`+pagePath(book)+`/agent/disconnect/`+childExactID+`"`, `Can submit and publish your changes`,
		`<summary>Pair only this page</summary>`, `data-agent-allow-submit-and-publish`, `Generate launcher code`,
		`python3 cave-agent.py --agent codex `+origin)
	if strings.Index(childHTML, primary) > strings.Index(childHTML, `<summary>Pair only this page</summary>`) || strings.Contains(childHTML, grantID) {
		t.Fatal("child settings did not prioritize community pairing or listed a root grant for revocation")
	}
	memberHTML := settings(childSettingsPath, member)
	contains(memberHTML, primary, `data-agent-owner-id="`+memberID+`"`)
	personalHTML := settings(aiSettings, admin)
	contains(personalHTML, `Authorize and copy`, `Generate launcher code`)
	for _, body := range []string{memberHTML, personalHTML} {
		if strings.Contains(body, `data-agent-allow-submit-and-publish`) || strings.Contains(body, `data-agent-community-allow-submit-and-publish`) {
			t.Fatal("non-admin or personal settings exposed the publish checkbox")
		}
	}
	if strings.Contains(personalHTML, primary) || strings.Contains(personalHTML, `data-agent-community-id`) {
		t.Fatal("personal settings exposed a community pairing")
	}
	call("GET", editorPath(book.ID), admin, "", nil, 303)
	call("POST", pagePath(book)+"/agent/disconnect/"+childExactID, admin, "", nil, 303)
	call("GET", status, "", childExact, nil, 401)
	describe(adminToken, book, adminID, true)
	call("POST", pagePath(root)+"/agent/disconnect/"+grantID, admin, "", nil, 303)
	call("GET", statusPath(book.ID), "", adminToken, nil, 401)
	post(messages, book.ID, message, 401)
	call("GET", status, "", legacy, nil, 200)

	// Opted-in publishing uses the descendant supplied on each call, not the anchor.
	publisher, publisherID := pair(book, admin, publishForm)
	connections, err = st.AgentConnections(ctx, root.ID, adminID)
	must(err)
	if len(connections) != 2 || !containsGrant(connections, publisherID, true, true) || !containsGrant(connections, legacyID, false, false) {
		t.Fatalf("opt-in stored incorrect flags or changed the existing grant: %+v", connections)
	}
	if got := read(call("GET", statusPath(book.ID), "", publisher, nil, 200)); got["can_submit_proposals"] != true || got["can_approve_own_proposals"] != true {
		t.Fatalf("publish flags missing from status: %v", got)
	}
	const submit, approve = "/api/agent/submit", "/api/agent/approve"
	call("POST", submit, "", publisher, revision, 400)
	call("POST", approve, "", publisher, decision, 400)
	decision["page_id"] = book.ID
	revision["page_id"] = book.ID
	if got := read(call("POST", submit, "", publisher, revision, 200)); got["proposal_id"] != proposal.ID || got["candidate_id"] != head {
		t.Fatalf("submit did not reuse the exact pending proposal: %v", got)
	}
	otherDraft, err := st.GetDraft(ctx, book.ID, memberID)
	must(err)
	otherRev, err := st.CommitAIEdit(ctx, otherDraft, map[string]string{"index.html": "Another member's candidate"}, true)
	must(err)
	otherDraft.HeadID = otherRev.ID
	otherProposal, err := st.Submit(ctx, otherDraft)
	must(err)
	call("POST", approve, "", publisher, map[string]any{"page_id": book.ID, "proposal_id": otherProposal.ID, "candidate_id": otherRev.ID}, 403)
	call("POST", approve, "", publisher, decision, 200)
	current, err = st.GetPage(ctx, book.ID)
	must(err)
	if current.LiveID != head {
		t.Fatal("opted-in community grant did not publish the exact descendant's candidate")
	}
}

func containsGrant(connections []store.AgentConnection, id string, communityScope, canPublish bool) bool {
	for _, c := range connections {
		if c.ID == id {
			return c.CommunityScope == communityScope && c.AllowApprove == canPublish && c.AllowSubmit == canPublish
		}
	}
	return false
}

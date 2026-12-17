package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestAgentPrivateSubpagePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	denied := func(err error) {
		t.Helper()
		if !errors.Is(err, store.ErrForbidden) {
			t.Fatalf("want store.ErrForbidden, got %v", err)
		}
	}
	login := func(name string) (string, string) {
		t.Helper()
		cookie, hash, err := newToken()
		must(err)
		u, err := openFixtureSession(ctx, st, name+"@private-child.test", hash, time.Now().UTC().Add(time.Hour))
		must(err)
		must(submitFixtureEntry(ctx, st, u.ID, name, "Private child fixture", "en", store.EntryOptions{}))
		return cookie, u.ID
	}
	must(st.Seed(ctx, ""))
	founder, founderID := login("founder")
	owner, ownerID := login("owner")
	member, memberID := login("member")
	seed := map[string]string{"index.html": "<h1>Public root</h1>"}
	root, err := st.CreateCommunity(ctx, founderID, "Private child fixture", "Test subpages", seed)
	must(err)
	must(st.SetCommunityMembership(ctx, root.ID, ownerID, true))
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, true))
	parent, err := st.CreateSubpage(ctx, root.ID, founderID, store.SubpageSpec{Name: "Public parent"}, seed)
	must(err)
	foreign, err := st.GetPageBySlug(ctx, "hacker-house")
	must(err)

	const origin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, origin, previewOrigin, bytes.Repeat([]byte{0x46}, 32))
	must(err)
	h := New(st, Config{AppURL: origin, PreviewURL: previewOrigin, PreviewLink: pv.Link})
	call := func(method, path, cookie, bearer string, payload any, want int, locale ...string) *httptest.ResponseRecorder {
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
		if len(locale) > 0 {
			r.Header.Set("Accept-Language", locale[0])
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if strings.Contains(path, "/agent/events") {
			streamCtx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
			defer cancel()
			r = r.WithContext(streamCtx)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %.500s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	get := func(path, cookie string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call("GET", path, cookie, "", nil, want)
	}
	read := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var data map[string]any
		must(json.Unmarshal(w.Body.Bytes(), &data))
		return data
	}
	pair := func(path, cookie string, form url.Values) (string, string) {
		t.Helper()
		result := read(call("POST", path+"/agent/pair", cookie, "", form, 200))
		token := read(call("POST", "/api/agent/exchange", "", "", map[string]any{"code": result["code"]}, 200))["token"].(string)
		return token, result["connection_id"].(string)
	}
	public := func(page store.Page, suffix string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/live/"+page.Slug+"/"+suffix, nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("live %s/%s: got %d, want %d", page.Slug, suffix, w.Code, want)
		}
		return w.Body.String()
	}
	communityForm := url.Values{"scope": {"community"}}
	token, grant := pair(pagePath(root), owner, communityForm)
	reviewerToken, _ := pair(pagePath(root), founder, communityForm)
	memberToken, _ := pair(pagePath(root), member, communityForm)
	exact, _ := pair(pagePath(root), owner, nil)
	personalToken, _ := pair(personalPath, owner, nil)

	const createPath = "/api/agent/subpages"
	const req1 = "00000000-0000-4000-8000-000000000201"
	const req2 = "00000000-0000-4000-8000-000000000202"
	const name = "Unlisted Child"
	create := func(bearer, requestID, parentID, title string, want int, lang ...string) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", createPath, "", bearer, map[string]string{"request_id": requestID, "parent_page_id": parentID, "name": title}, want, lang...)
	}
	create("", req1, parent.ID, name, 401)
	create(token, "invalid", parent.ID, name, 400)
	create(token, req1, parent.ID, " ", 400)
	create(token, req1, foreign.ID, name, 403)
	create(exact, req1, parent.ID, name, 403)
	create(personalToken, req1, parent.ID, name, 403)
	create(memberToken, req1, parent.ID, name, 403)
	call("POST", createPath, "", token, map[string]string{"request_id": req1, "parent_page_id": parent.ID, "name": name, "draft_owner_id": founderID}, 400)
	receipt := read(create(token, req1, parent.ID, "  Unlisted\tChild ", 200, "zh-CN"))
	child, err := st.GetPage(ctx, receipt["page_id"].(string))
	must(err)
	path, uuidPath := pagePath(child), "/pages/"+child.ID
	want := map[string]any{"request_id": req1, "community_id": root.ID, "draft_owner_id": ownerID, "parent_page_id": parent.ID,
		"page_id": child.ID, "page_path": path, "editor_url": origin + editorPath(child.ID)}
	if !maps.Equal(receipt, want) || child.Kind != "shared" || !child.IsUnpublished() || child.PublicRevisionID() != "" || child.Title != name {
		t.Fatalf("private receipt=%v page=%+v", receipt, child)
	}
	if id, ok := strings.CutPrefix(child.Slug, "agent--"); !ok || !revisionID(id) {
		t.Fatalf("expected opaque child slug, got %q", child.Slug)
	}
	var rawKind string
	var rawOwner sql.NullString
	must(db.QueryRowContext(ctx, `SELECT kind, unpublished_owner_id FROM pages WHERE id=$1`, child.ID).Scan(&rawKind, &rawOwner))
	if rawKind != "unpublished" || rawOwner.String != ownerID {
		t.Fatalf("wrong private database state: %q, %v", rawKind, rawOwner)
	}
	if replay := read(create(token, req1, parent.ID, name, 200, "en")); !maps.Equal(receipt, replay) {
		t.Fatalf("changed locale/whitespace changed receipt: %v", replay)
	}
	initial, err := st.Revision(ctx, child.ID, child.LiveID)
	must(err)
	if !strings.Contains(initial.Files["index.html"], `lang="zh-CN"`) {
		t.Fatal("replay replaced server-defined localized seed")
	}
	create(token, req1, parent.ID, "Different name", 409)
	create(token, req1, root.ID, name, 409)
	create(token, req2, parent.ID, "unlisted child", 409)
	otherReceipt := read(create(reviewerToken, req1, parent.ID, "unlisted child", 200))
	otherChild, err := st.GetPage(ctx, otherReceipt["page_id"].(string))
	must(err)
	if otherChild.ID == child.ID || otherChild.Slug == child.Slug || otherChild.UnpublishedOwnerID != founderID {
		t.Fatalf("other admin did not get an independent private child: %+v", otherChild)
	}
	create(token, req2, child.ID, "Nested", 403)
	call("POST", path+"/subpages", owner, "", url.Values{"name": {"Nested"}}, 404)
	call("POST", path+"/subpages", founder, "", url.Values{"name": {"Nested"}}, 404)
	if _, err := st.CreateSubpage(ctx, child.ID, ownerID, store.SubpageSpec{Name: "Nested"}, seed); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("store allowed hidden parent: %v", err)
	}
	if children, err := st.ChildPages(ctx, parent.ID); err != nil || len(children) != 0 {
		t.Fatalf("unpublished in public child list: %+v, %v", children, err)
	}
	parentDraft, parentProposals := draftPath(parent, ""), reviewPath(parent.ID)
	parentAdmin := pagePath(parent) + "?panel=admin"
	ownRow := `href="` + editorPath(child.ID) + `">` + name + `</a> · `
	assertHTML := func(url, cookie string, want, absent []string) {
		t.Helper()
		body := get(url, cookie, 200).Body.String()
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Fatalf("%s HTML missing %q", url, text)
			}
		}
		for _, text := range absent {
			if strings.Contains(body, text) {
				t.Fatalf("%s HTML unexpectedly contains %q", url, text)
			}
		}
	}
	private := []string{name, child.ID, path}
	assertHTML(parentDraft, owner, []string{"Your unpublished subpages", ownRow + "Draft"}, []string{`data-cave-page-link href="` + path + `"`})
	assertHTML(draftPath(root, ""), owner, nil, private)
	for _, cookie := range []string{"", owner, founder, member} {
		assertHTML(pagePath(parent), cookie, nil, append([]string{`class="subpage-nav subpage-index"`}, private...))
		assertHTML(parentProposals, cookie, nil, private)
	}
	assertHTML(parentDraft, founder, []string{editorPath(otherChild.ID)}, private)
	assertHTML(parentDraft, owner, nil, []string{editorPath(otherChild.ID)})
	assertHTML(parentDraft, member, nil, private)
	assertHTML(parentAdmin, founder, []string{`action="` + pagePath(parent) + `/subpages"`, "Create a blank public subpage"}, private)
	for _, suffix := range []string{"", child.LiveID + "/", ".cave/data/page"} {
		public(child, suffix, 404)
	}
	missingPath := pagePath(root) + "/p/this-child-does-not-exist"
	if get(path, "", 404).Body.String() != get(missingPath, "", 404).Body.String() {
		t.Fatal("anonymous board responses distinguished hidden and missing children")
	}
	for _, cookie := range []string{"", founder, member} {
		for _, query := range []string{"", "?view=draft", "?view=published", "?panel=admin", "?view=draft&panel=settings"} {
			get(path+query, cookie, 404)
		}
		get(reviewPath(child.ID), cookie, 404)
	}
	if w := get(editorPath(child.ID), "", 303); w.Header().Get("Location") != "/login" {
		t.Fatal("signed-out editor did not go to login")
	}
	if w := get(path, owner, 303); w.Header().Get("Location") != draftPath(child, "") {
		t.Fatal("owner's bare URL did not route to the exact draft")
	}
	if w := get(editorPath(child.ID), owner, 303); w.Header().Get("Location") != draftPath(child, "") {
		t.Fatal("discovered exact editor link did not lead to the child draft")
	}
	assertHTML(draftPath(child, ""), owner, []string{"The subpage stays unpublished until approved", "Pair community and copy"},
		[]string{"View published page", "Manage custom posts", `action="` + path + `/subpages"`, "data-agent-allow-submit-and-publish"})
	for _, path := range []string{editorPath(child.ID), uuidPath + "/threads", sourcePath(child.ID, "draft"), sourcePath(child.ID, "published"), uuidPath + "/posts", path + "/agent/events?after=0"} {
		get(path, founder, 404)
	}
	get(sourcePath(child.ID, "published"), owner, 404)
	get(uuidPath+"/posts", owner, 404)
	for _, suffix := range []string{"/images", "/draft/rebase", "/draft/apply", "/threads"} {
		call("POST", uuidPath+suffix, founder, "", url.Values{}, 404)
	}
	_, err = st.GetDraft(ctx, child.ID, founderID)
	denied(err)
	badDraft := store.Draft{PageID: child.ID, UserID: founderID, BaseID: child.LiveID, HeadID: child.LiveID}
	_, err = st.SaveDraftCheckpoint(ctx, badDraft)
	denied(err)
	_, err = st.RebaseDraft(ctx, badDraft, child.LiveID, false, nil)
	denied(err)
	_, err = st.Submit(ctx, badDraft)
	denied(err)
	call("POST", path+"/agent/pair", founder, "", url.Values{}, 404)
	call("POST", path+"/agent/pair", owner, "", url.Values{"allow_submit_and_publish": {"yes"}}, 403)
	ownerExact, exactGrant := pair(path, owner, nil)
	status := "/api/agent/status?page_id=" + child.ID
	call("GET", status, "", reviewerToken, nil, 403)
	call("GET", status, "", memberToken, nil, 403)
	if s := read(call("GET", status, "", token, nil, 200)); s["draft_owner_id"] != ownerID || s["can_create_subpages"] != false {
		t.Fatalf("wrong hidden target capabilities: %v", s)
	}
	call("GET", status, "", ownerExact, nil, 200)

	const editTurn = "00000000-0000-4000-8000-000000000203"
	message := map[string]string{"page_id": child.ID, "turn_id": editTurn, "prompt": "Edit the unlisted child"}
	call("POST", "/api/agent/messages", "", reviewerToken, message, 403)
	if snap := read(call("POST", "/api/agent/messages", "", token, message, 200)); snap["page_kind"] != "community" {
		t.Fatalf("want community agent snapshot kind, got %v", snap["page_kind"])
	}
	candidateID := read(call("POST", "/api/agent/finish", "", token, map[string]any{"page_id": child.ID, "turn_id": editTurn,
		"revision_id": child.LiveID, "files": map[string]string{"index.html": "<h1>Pinned candidate</h1>"}}, 200))["revision_id"].(string)
	get(sourcePath(child.ID, "draft"), owner, 200)
	if stream := get(path+"/agent/events?after=0", owner, 200).Body.String(); !strings.Contains(stream, candidateID) {
		t.Fatal("owner could not read its own draft event")
	}
	call("POST", "/api/agent/save", "", token, map[string]string{"page_id": child.ID, "revision_id": candidateID}, 200)
	// Even a corrupted/older exact grant with publication flags cannot use them here.
	_, err = db.ExecContext(ctx, `UPDATE agent_connections SET allow_approve=true, allow_submit=true WHERE id=$1`, exactGrant)
	must(err)
	if status := read(call("GET", status, "", ownerExact, nil, 200)); status["can_approve_own_proposals"] != nil || status["can_submit_proposals"] != nil {
		t.Fatal("hidden exact grant advertised submit or approval")
	}
	call("POST", "/api/agent/submit", "", ownerExact, map[string]string{"revision_id": candidateID}, 403)
	prepared := read(call("POST", "/api/agent/prepare-submission", "", token, map[string]string{"page_id": child.ID, "revision_id": candidateID}, 200))
	confirm, err := url.Parse(prepared["confirmation_url"].(string))
	must(err)
	get(confirm.RequestURI(), founder, 403)
	forged := confirm.Query()
	forged.Set("owner_id", founderID)
	get(confirm.Path+"?"+forged.Encode(), founder, 404)
	assertHTML(confirm.RequestURI(), owner, []string{"Submitting shares this exact revision with community admins"}, []string{"public proposal"})
	get(reviewPath(child.ID), founder, 404)
	assertHTML(parentProposals, founder, nil, private) // Preparing and viewing confirmation is not submission.
	submit := func() (string, string, []string) {
		t.Helper()
		reviewURL := call("POST", confirm.Path, owner, "", confirm.Query(), 303).Header().Get("Location")
		proposalID := strings.TrimPrefix(reviewURL, reviewPath(child.ID)+"/")
		if !revisionID(proposalID) {
			t.Fatalf("bad signed-in submission redirect: %q", reviewURL)
		}
		pending := []string{"Subpages awaiting first publication", `href="` + reviewURL + `">` + name + `</a> · Awaiting review`}
		assertHTML(parentProposals, founder, pending, []string{editorPath(child.ID)})
		return reviewURL, proposalID, pending
	}
	reviewURL, proposalID, pending := submit()
	assertHTML(parentDraft, owner, []string{ownRow + "Awaiting review"}, []string{reviewURL})
	for _, surface := range []string{parentDraft, parentAdmin, reviewPath(root.ID)} {
		assertHTML(surface, founder, nil, private)
	}
	for _, cookie := range []string{"", member} {
		assertHTML(parentProposals, cookie, nil, private)
	}
	assertHTML(reviewPath(child.ID), founder, []string{`href="` + parentProposals + `"`, "Only the draft owner and community admins"}, []string{`href="` + path + `"`})
	assertHTML(reviewURL, founder, []string{"Unpublished subpage", "Approve and publish"}, []string{`href="` + path + `"`, editorPath(child.ID)})
	assertHTML(reviewURL, owner, []string{`href="` + editorPath(child.ID) + `">` + name + `</a>`}, nil)
	call("POST", reviewURL, founder, "", url.Values{"candidate_id": {candidateID}, "decision": {"reject"}}, 303)
	assertHTML(parentProposals, founder, nil, private)
	assertHTML(parentDraft, owner, []string{ownRow + "Draft"}, []string{ownRow + "Awaiting review"})
	rejected := reviewURL
	denied(st.RemoveProposal(ctx, child.ID, proposalID, memberID))
	must(st.RemoveProposal(ctx, child.ID, proposalID, founderID))
	get(rejected, founder, 404)
	reviewURL, proposalID, pending = submit()
	assertHTML(parentProposals, founder, pending, []string{rejected})
	var oldChild, oldProposal bool
	must(db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM pages WHERE parent_id=$1 AND id=$2 AND kind='shared'),
		EXISTS(SELECT 1 FROM proposals pr JOIN pages p ON p.id=pr.page_id AND p.kind='shared'
			WHERE pr.page_id=$2 AND pr.id=$3 AND pr.removed_at IS NULL)`, parent.ID, child.ID, proposalID).Scan(&oldChild, &oldProposal))
	if oldChild || oldProposal {
		t.Fatal("v46 shared-kind queries found the private child or proposal")
	}
	if proposals, err := st.Proposals(ctx, child.ID); err != nil || len(proposals) != 0 {
		t.Fatalf("public proposal list exposed private proposal: %v, %v", proposals, err)
	}
	_, err = st.ReviewProposal(ctx, child.ID, proposalID)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("public proposal lookup exposed private proposal: %v", err)
	}
	decision := url.Values{"candidate_id": {candidateID}, "decision": {"approve"}}
	for _, bearer := range []string{token, reviewerToken, ownerExact} {
		call("POST", "/api/agent/approve", "", bearer, map[string]string{"proposal_id": proposalID, "candidate_id": candidateID}, 403)
	}
	get(reviewURL, "", 404)
	get(reviewURL, member, 404)
	get(path+"?view=draft", founder, 404)
	get(reviewPath(child.ID), founder, 200)
	call("POST", reviewURL, member, "", decision, 404)
	call("POST", reviewURL+"/like", member, "", url.Values{"like": {"yes"}}, 404)
	call("POST", reviewURL+"/comments", member, "", url.Values{"body": {"Not authorized"}}, 404)
	denied(st.SetProposalLike(ctx, child.ID, proposalID, memberID, true))
	denied(st.AddProposalComment(ctx, child.ID, proposalID, memberID, "Not authorized"))
	call("POST", reviewURL+"/like", founder, "", url.Values{"like": {"yes"}}, 303)
	call("POST", reviewURL+"/comments", founder, "", url.Values{"body": {"Reviewer note"}}, 303)
	if comments, err := st.ProposalComments(ctx, child.ID, proposalID, 20, 0); err != nil || len(comments) != 0 {
		t.Fatalf("public discussion exposed private comment: %v, %v", comments, err)
	}
	must(st.SetCommunityMembership(ctx, root.ID, memberID, true))
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, memberID, true))
	get(reviewURL, member, 200)
	assertHTML(parentProposals, member, pending, nil)
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, memberID, false))
	get(reviewURL, member, 404)
	assertHTML(parentProposals, member, nil, private)
	if _, err := st.ReviewProposalForViewer(ctx, child.ID, proposalID, memberID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("proposal read did not recheck current reviewer access: %v", err)
	}

	d, err := st.GetDraft(ctx, child.ID, ownerID)
	must(err)
	newHead, err := st.CommitAIEdit(ctx, d, map[string]string{"index.html": "<h1>Newer private head</h1>"}, true)
	must(err)
	if html := get(reviewURL, founder, 200).Body.String(); !strings.Contains(html, "Pinned candidate") || strings.Contains(html, "Newer private head") || !strings.Contains(html, "Reviewer note") {
		t.Fatal("reviewer did not see only the pinned candidate and discussion")
	}
	call("POST", reviewURL, founder, "", url.Values{"candidate_id": {newHead.ID}, "decision": {"approve"}}, 409)
	public(child, "", 404)
	// Neither private child reserved the normal browser name or slug.
	browserCreate := pagePath(parent) + "/subpages"
	browserPath := pagePath(root) + "/p/unlisted-child"
	if w := call("POST", browserCreate, founder, "", url.Values{"name": {name}}, 303); w.Header().Get("Location") != browserPath {
		t.Fatalf("unpublished child consumed the browser slug: %q", w.Header().Get("Location"))
	}
	call("POST", browserCreate, founder, "", url.Values{"name": {"unlisted child"}}, 409)
	get(browserPath, "", 200)
	assertHTML(pagePath(parent), "", []string{browserPath}, []string{path, pagePath(otherChild)})
	call("POST", reviewURL, founder, "", decision, 303)
	published, err := st.GetPage(ctx, child.ID)
	must(err)
	must(db.QueryRowContext(ctx, `SELECT kind, unpublished_owner_id FROM pages WHERE id=$1`, child.ID).Scan(&rawKind, &rawOwner))
	if rawKind != "shared" || rawOwner.Valid || published.IsUnpublished() || published.Slug != child.Slug || published.PublicRevisionID() != candidateID {
		t.Fatalf("first approval did not publish the exact candidate: %+v", published)
	}
	if latest := public(child, "", 200); !strings.Contains(latest, "Pinned candidate") || strings.Contains(latest, "Newer private head") {
		t.Fatal("public preview did not serve the exact approved snapshot")
	}
	public(child, newHead.ID+"/", 404)
	canonical := pagePath(root) + "/p/unlisted-child-2"
	if pagePath(published) != canonical || get(path+"?view=published&lang=en", "", 308).Header().Get("Location") != canonical+"?view=published&lang=en" {
		t.Fatalf("first approval did not create the expected canonical path: %+v", published)
	}
	get(canonical, "", 200)
	assertHTML(reviewPath(child.ID), "", []string{`href="` + canonical + `"`}, nil)
	get(reviewURL, "", 200)
	publicRow := `href="` + canonical + `">` + name + `</a>`
	browserRow := `href="` + browserPath + `">` + name + `</a>`
	assertHTML(pagePath(parent), "", []string{`class="subpage-nav subpage-index"`, `<summary>Index</summary>`, publicRow, browserRow}, []string{"Your unpublished subpages", pagePath(otherChild)})
	assertHTML(parentDraft, owner, []string{publicRow, browserRow}, []string{ownRow, "Your unpublished subpages"})
	assertHTML(parentProposals, founder, nil, []string{"Subpages awaiting first publication", editorPath(otherChild.ID)})
	if children, err := st.ChildPages(ctx, parent.ID); err != nil || len(children) != 2 || children[0].ID != child.ID || children[1].Slug != "unlisted-child" {
		t.Fatalf("expected only the two public siblings: %+v, %v", children, err)
	}
	for _, anchor := range []store.Page{root, parent} {
		unchanged, err := st.GetPage(ctx, anchor.ID)
		must(err)
		if unchanged.PublicRevisionID() != anchor.LiveID {
			t.Fatal("first approval moved an ancestor's pin")
		}
	}
	if s := read(call("GET", status, "", token, nil, 200)); s["page_path"] != canonical || s["page_id"] != child.ID {
		t.Fatalf("published status did not report the same exact page with its canonical path: %v", s)
	}
	receipt["page_path"] = canonical
	if replay := read(create(token, req1, parent.ID, name, 200)); !maps.Equal(receipt, replay) {
		t.Fatalf("publication changed receipt fields other than the app path: %v", replay)
	}
	second := read(create(token, req2, child.ID, "Now allowed below public parent", 200))["page_id"].(string)
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, false))
	create(token, req1, parent.ID, name, 403)
	create(token, req2, child.ID, "Now allowed below public parent", 403)
	call("GET", "/api/agent/status?page_id="+second, "", token, nil, 200) // Role loss does not remove private editing.
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, true))
	call("POST", pagePath(root)+"/agent/disconnect/"+grant, owner, "", nil, 303)
	create(token, req1, parent.ID, name, 401)
	get(editorPath(second), owner, 303) // Revoking a grant does not remove the page or its owner.

	// A new opt-in can automate first publication; save and finish still only stage edits.
	publishForm := url.Values{"scope": {"community"}, "allow_submit_and_publish": {"yes"}, "draft_owner_id": {ownerID}}
	publisher, publishGrant := pair(pagePath(parent), owner, publishForm)
	otherPublisher, _ := pair(pagePath(root), founder, url.Values{"scope": {"community"}, "allow_submit_and_publish": {"yes"}, "draft_owner_id": {founderID}})
	const autoReq, autoTurn = "00000000-0000-4000-8000-000000000204", "00000000-0000-4000-8000-000000000205"
	const autoName, autoSlug = "Automated first publication", "reviewed-work"
	createNamed := func(slug string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", createPath, "", publisher, map[string]string{"request_id": autoReq, "parent_page_id": parent.ID, "name": autoName, "url_slug": slug}, want)
	}
	createNamed("../invalid-path", 400)
	autoReceipt := read(createNamed(autoSlug, 200))
	auto, err := st.GetPage(ctx, autoReceipt["page_id"].(string))
	must(err)
	autoPath := pagePath(auto)
	requestedPath := pagePath(root) + "/p/" + autoSlug
	if auto.PublicSlug != "" || autoPath == requestedPath || autoReceipt["page_path"] != autoPath {
		t.Fatal("a private URL preference replaced the opaque path")
	}
	get(requestedPath, "", 404)
	get(requestedPath, owner, 404)
	createNamed("different-preference", 409)
	create(publisher, autoReq, parent.ID, autoName, 409)
	if replay := read(createNamed(autoSlug, 200)); !maps.Equal(autoReceipt, replay) {
		t.Fatalf("same named creation returned a different receipt: %v", replay)
	}
	autoStatus := "/api/agent/status?page_id=" + auto.ID
	assertPublishFlags := func(bearer string, allowed bool) {
		t.Helper()
		s := read(call("GET", autoStatus, "", bearer, nil, 200))
		var flag any
		if allowed {
			flag = true
		}
		if s["can_submit_proposals"] != flag || s["can_approve_own_proposals"] != flag ||
			s["can_submit_first_publication"] != flag || s["can_create_subpages"] != false {
			t.Fatalf("unexpected hidden target capabilities: %v", s)
		}
	}
	assertPublishFlags(publisher, true)
	call("GET", autoStatus, "", otherPublisher, nil, 403)
	call("POST", "/api/agent/messages", "", publisher, map[string]string{"page_id": auto.ID, "turn_id": autoTurn, "prompt": "Edit a private child"}, 200)
	autoHead := read(call("POST", "/api/agent/finish", "", publisher, map[string]any{"page_id": auto.ID, "turn_id": autoTurn,
		"revision_id": auto.LiveID, "files": map[string]string{"index.html": "<h1>First automated candidate</h1>"}}, 200))["revision_id"].(string)
	autoDraft := map[string]string{"page_id": auto.ID, "revision_id": autoHead}
	call("POST", "/api/agent/save", "", publisher, autoDraft, 200)
	if proposals, err := st.ProposalsForViewer(ctx, auto.ID, ownerID); err != nil || len(proposals) != 0 {
		t.Fatalf("finish or save submitted a proposal: %+v, %v", proposals, err)
	}
	public(auto, "", 404)
	get(reviewPath(auto.ID), founder, 404)

	const submitPath, approvePath = "/api/agent/submit", "/api/agent/approve"
	const firstPublication = "first_publication"
	guardedSubmit := func(bearer, pageID, head string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", submitPath, "", bearer, map[string]string{"page_id": pageID, "revision_id": head, "precondition": firstPublication}, want)
	}
	submitAgent := func(bearer, pageID, head string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", submitPath, "", bearer, map[string]string{"page_id": pageID, "revision_id": head}, want)
	}
	approveAgent := func(bearer, pageID, id, candidate string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", approvePath, "", bearer, map[string]string{"page_id": pageID, "proposal_id": id, "candidate_id": candidate}, want)
	}
	call("POST", submitPath, "", publisher, map[string]any{"page_id": nil, "revision_id": autoHead}, 400)
	call("POST", submitPath+"?page_id="+auto.ID, "", publisher, map[string]string{"revision_id": autoHead, "precondition": firstPublication}, 400)
	for _, precondition := range []any{nil, false, "typo"} {
		call("POST", submitPath, "", publisher, map[string]any{"page_id": auto.ID, "revision_id": autoHead, "precondition": precondition}, 400)
	}
	for _, path := range []string{"/api/agent/save", "/api/agent/prepare-submission"} {
		call("POST", path, "", publisher, map[string]string{"page_id": auto.ID, "revision_id": autoHead, "precondition": firstPublication}, 400)
	}
	for _, wrong := range []string{root.ID, parent.ID, child.ID} { // Sibling and ancestors are in scope but have different drafts.
		submitAgent(publisher, wrong, autoHead, 409)
	}
	guardedSubmit(publisher, auto.ID, candidateID, 409)
	guardedSubmit(otherPublisher, auto.ID, autoHead, 403)
	pendingAuto := read(guardedSubmit(publisher, auto.ID, autoHead, 200))
	autoProposal := pendingAuto["proposal_id"].(string)
	autoReview := reviewPath(auto.ID) + "/" + autoProposal
	if pendingAuto["status"] != "pending" || pendingAuto["candidate_id"] != autoHead || pendingAuto["proposal_url"] != origin+autoReview {
		t.Fatalf("unexpected first submit response: %v", pendingAuto)
	}
	readProposal := func(id string) store.Proposal {
		t.Helper()
		p, err := st.ReviewProposalForViewer(ctx, auto.ID, id, ownerID)
		must(err)
		return p
	}
	original := readProposal(autoProposal)
	if replay := read(guardedSubmit(publisher, auto.ID, autoHead, 200)); !maps.Equal(replay, pendingAuto) || readProposal(autoProposal) != original {
		t.Fatalf("guarded replay changed the pending receipt or proposal: %v", replay)
	}
	// Fixture-only row: Cave only lets the hidden owner submit. The page-wide
	// guard must still refuse an unrelated pending row before exact reuse.
	var unrelated string
	must(db.QueryRowContext(ctx, `INSERT INTO proposals (page_id,author_id,base_id,candidate_id)
		VALUES ($1,$2,$3,$4) RETURNING id`, auto.ID, founderID, auto.LiveID, autoHead).Scan(&unrelated))
	unrelatedBefore := readProposal(unrelated)
	guardedSubmit(publisher, auto.ID, autoHead, 409)
	if readProposal(unrelated) != unrelatedBefore || readProposal(autoProposal) != original {
		t.Fatal("guarded conflict mutated a pending proposal")
	}
	_, err = db.ExecContext(ctx, `DELETE FROM proposals WHERE id=$1`, unrelated)
	must(err)
	public(auto, "", 404)
	get(autoPath, "", 404)
	get(autoReview, "", 404)
	get(autoReview, member, 404)
	assertHTML(autoReview, founder, []string{"First automated candidate", "<code>" + autoSlug + "</code>"}, []string{editorPath(auto.ID)})
	get(autoReview, owner, 200)
	get(requestedPath, "", 404)
	if w := call("POST", browserCreate, founder, "", url.Values{"name": {"Already public"}, "url_slug": {autoSlug}}, 303); w.Header().Get("Location") != requestedPath {
		t.Fatalf("the unpublished preference reserved the public URL: %q", w.Header().Get("Location"))
	}
	assertHTML(requestedPath, "", []string{"Already public"}, []string{autoName})
	assertHTML(parentProposals, founder, []string{autoReview}, nil)
	assertHTML(parentProposals, member, nil, []string{autoReview, autoName})

	// Even valid proposals and drafts on other targets cannot substitute for the requested page.
	foreignOwned, err := st.CreateCommunity(ctx, ownerID, "Another automation community", "Isolation fixture", seed)
	must(err)
	makeProposal := func(p store.Page) store.Proposal {
		t.Helper()
		d, err := st.GetDraft(ctx, p.ID, ownerID)
		must(err)
		r, err := st.CommitAIEdit(ctx, d, map[string]string{"index.html": "Not the hidden child"}, true)
		must(err)
		d.HeadID = r.ID
		proposal, err := st.Submit(ctx, d)
		must(err)
		return proposal
	}
	rootProposal, foreignProposal := makeProposal(root), makeProposal(foreignOwned)
	guardedSubmit(publisher, foreignOwned.ID, foreignProposal.CandidateID, 403)
	approveAgent(publisher, foreignOwned.ID, foreignProposal.ID, foreignProposal.CandidateID, 403)
	approveAgent(publisher, auto.ID, rootProposal.ID, rootProposal.CandidateID, 403)
	approveAgent(publisher, auto.ID, proposalID, candidateID, 403) // Real proposal ID from a sibling.
	for _, wrong := range []string{root.ID, parent.ID, child.ID} {
		approveAgent(publisher, wrong, autoProposal, autoHead, 403)
	}
	approveAgent(otherPublisher, auto.ID, autoProposal, autoHead, 403)
	call("POST", approvePath, "", publisher, map[string]any{"page_id": true, "proposal_id": autoProposal, "candidate_id": autoHead}, 400)
	rootExact, _ := pair(pagePath(root), owner, url.Values{"allow_submit_and_publish": {"yes"}})
	guardedSubmit(rootExact, auto.ID, autoHead, 403)
	approveAgent(rootExact, auto.ID, autoProposal, autoHead, 403)

	autoWorking, err := st.GetDraft(ctx, auto.ID, ownerID)
	must(err)
	autoNext, err := st.CommitAIEdit(ctx, autoWorking, map[string]string{"index.html": "<h1>Replacement automated candidate</h1>"}, true)
	must(err)
	guardedSubmit(publisher, auto.ID, autoHead, 409) // No longer the draft head.
	guardedSubmit(publisher, auto.ID, autoNext.ID, 409)
	if readProposal(autoProposal) != original {
		t.Fatal("guarded submit replaced a different candidate")
	}
	if replaced := read(submitAgent(publisher, auto.ID, autoNext.ID, 200)); replaced["proposal_id"] != autoProposal || replaced["candidate_id"] != autoNext.ID {
		t.Fatalf("ordinary replacement moved off the exact proposal: %v", replaced)
	}
	approveAgent(publisher, auto.ID, autoProposal, autoHead, 409)    // Previous reviewed candidate.
	approveAgent(publisher, auto.ID, autoProposal, candidateID, 409) // Different page's revision.
	must(st.Decide(ctx, auto.ID, autoProposal, founderID, autoNext.ID, false))
	guardedSubmit(publisher, auto.ID, autoNext.ID, 409)
	must(st.RemoveProposal(ctx, auto.ID, autoProposal, founderID))
	guardedSubmit(publisher, auto.ID, autoNext.ID, 409)
	var rowCount int
	var rejectedAndRemoved bool
	must(db.QueryRowContext(ctx, `SELECT count(*), bool_and(id=$2 AND candidate_id=$3 AND status='rejected' AND removed_at IS NOT NULL)
		FROM proposals WHERE page_id=$1`, auto.ID, autoProposal, autoNext.ID).Scan(&rowCount, &rejectedAndRemoved))
	if rowCount != 1 || !rejectedAndRemoved {
		t.Fatal("guarded submit reopened or changed a removed rejection")
	}

	autoWorking.HeadID = autoNext.ID
	const readyBody = "<h1>Reviewed candidate after rejection</h1>"
	autoReady, err := st.CommitAIEdit(ctx, autoWorking, map[string]string{"index.html": readyBody}, true)
	must(err)
	autoWorking.HeadID = autoReady.ID
	// A signed-in submission of the exact same draft can race the guard.
	// Either may insert; the guarded operation must return the one receipt.
	type submitResult struct {
		p   store.Proposal
		err error
	}
	ordinary := make(chan submitResult, 1)
	go func(d store.Draft) {
		p, err := st.Submit(ctx, d)
		ordinary <- submitResult{p, err}
	}(autoWorking)
	ready := read(guardedSubmit(publisher, auto.ID, autoReady.ID, 200))
	autoProposal = ready["proposal_id"].(string)
	autoReview = reviewPath(auto.ID) + "/" + autoProposal
	if manual := <-ordinary; !(manual.err == nil && manual.p.ID == autoProposal) && !errors.Is(manual.err, store.ErrConflict) {
		t.Fatalf("racing exact submission returned a different proposal: %+v", manual)
	}
	if proposals, err := st.ProposalsForViewer(ctx, auto.ID, ownerID); err != nil || len(proposals) != 1 || proposals[0].ID != autoProposal || proposals[0].CandidateID != autoReady.ID {
		t.Fatalf("racing submits did not leave one exact pending receipt: %+v, %v", proposals, err)
	}
	autoPrivate, err := st.CommitAIEdit(ctx, autoWorking, map[string]string{"index.html": "<h1>Still a private working draft</h1>"}, false)
	must(err)

	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, false))
	assertPublishFlags(publisher, false)
	call("POST", autoPath+"/agent/pair", owner, "", publishForm, 403)
	guardedSubmit(publisher, auto.ID, autoPrivate.ID, 403)
	approveAgent(publisher, auto.ID, autoProposal, autoReady.ID, 403)
	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, true))
	assertPublishFlags(publisher, true)
	call("POST", pagePath(root)+"/agent/disconnect/"+publishGrant, owner, "", nil, 303)
	call("GET", autoStatus, "", publisher, nil, 401)
	guardedSubmit(publisher, auto.ID, autoPrivate.ID, 401)
	approveAgent(publisher, auto.ID, autoProposal, autoReady.ID, 401)
	public(auto, "", 404)

	publisher, _ = pair(autoPath, owner, publishForm) // The owner's hidden page still anchors the grant at the root.
	guardConflict := make(chan error, 1)
	go func() {
		_, err := st.AgentSubmitDraft(ctx, agentCredentialHash(publisher), store.AgentTarget{PageID: auto.ID}, autoPrivate.ID, true)
		guardConflict <- err
	}()
	approveAgent(publisher, auto.ID, autoProposal, autoReady.ID, 200)
	if err := <-guardConflict; !errors.Is(err, store.ErrFirstPublicationConflict) {
		t.Fatalf("guard racing approval must see the unrelated pending proposal or the now-public page, got %v", err)
	}
	guardedSubmit(publisher, auto.ID, autoPrivate.ID, 409)
	if s := read(call("GET", autoStatus, "", publisher, nil, 200)); s["can_submit_first_publication"] != nil || s["can_submit_proposals"] != true {
		t.Fatalf("public target should advertise ordinary submission only: %v", s)
	}
	autoPublished, err := st.GetPage(ctx, auto.ID)
	must(err)
	if autoPublished.IsUnpublished() || autoPublished.Slug != auto.Slug || autoPublished.PublicRevisionID() != autoReady.ID {
		t.Fatalf("first approval did not promote the exact child and proposal candidate: %+v", autoPublished)
	}
	canonicalAutoPath := requestedPath + "-2"
	if autoPublished.RequestedURLSlug != autoSlug || pagePath(autoPublished) != canonicalAutoPath ||
		get(autoPath+"?lang=en", "", 308).Header().Get("Location") != canonicalAutoPath+"?lang=en" {
		t.Fatalf("first approval did not apply the named URL with a collision suffix: %+v", autoPublished)
	}
	assertHTML(canonicalAutoPath, "", []string{autoName}, []string{"Already public"})
	assertHTML(requestedPath, "", []string{"Already public"}, []string{autoName})
	if s := read(call("GET", autoStatus, "", publisher, nil, 200)); s["page_path"] != canonicalAutoPath || s["page_id"] != auto.ID {
		t.Fatalf("status did not report the actual public URL for the same page: %v", s)
	}
	if html := public(auto, "", 200); !strings.Contains(html, readyBody) || strings.Contains(html, "Still a private working draft") {
		t.Fatal("public preview did not serve only the approved candidate")
	}
	public(auto, autoPrivate.ID+"/", 404)
	get(autoReview, "", 200)
	for _, unchanged := range []store.Page{root, parent, published, foreignOwned} {
		got, err := st.GetPage(ctx, unchanged.ID)
		must(err)
		if got.PublicRevisionID() != unchanged.LiveID {
			t.Fatalf("first publication moved another page's pin: %s", unchanged.ID)
		}
	}

	must(st.SetCommunityAdmin(ctx, root.ID, founderID, ownerID, false))
	must(st.ProposeDeletion(ctx, root.ID, founderID))
	count, err := st.SettleDeletions(ctx, time.Now().UTC().Add(store.DeletionWeek+time.Minute))
	must(err)
	deleted, err := st.GetPage(ctx, second)
	must(err)
	if count != 1 || deleted.Kind != "deleted" || deleted.UnpublishedOwnerID != ownerID {
		t.Fatalf("soft deletion lost the hidden owner: count=%d page=%+v", count, deleted)
	}
}

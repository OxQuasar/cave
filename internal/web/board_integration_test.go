package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func documentSource(t *testing.T, body string) string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var src string
	for n := range doc.Descendants() {
		if n.Data != "iframe" || n.Type != html.ElementNode {
			continue
		}
		var preview bool
		var url string
		for _, attr := range n.Attr {
			if attr.Key == "data-cave-preview" {
				preview = true
			}
			if attr.Key == "src" {
				url = attr.Val
			}
		}
		if preview {
			if src != "" {
				t.Fatal("multiple page previews")
			}
			src = url
		}
	}
	if src == "" {
		t.Fatal("missing document preview")
	}
	return src
}

func TestBoardAdminPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const adminEmail, peerEmail = "board-admin@example.test", "peer-admin@example.test"
	const rootOnlyEmail, invitedRootEmail = "root-only@example.test", "invited-root@example.test"
	if err := st.SetRootAdmins(ctx, []string{adminEmail, rootOnlyEmail, invitedRootEmail}); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{adminEmail, peerEmail} {
		if err := st.Seed(ctx, email); err != nil {
			t.Fatal(err)
		}
	}
	login := func(email string) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	admin, adminUser := login(adminEmail)
	rootOnly, rootOnlyUser := login(rootOnlyEmail)
	admit := func(user store.User) {
		t.Helper()
		if err := submitFixtureEntry(ctx, st, user.ID, "Board member", "Board test", "en", store.EntryOptions{RequireApproval: true}); err != nil {
			t.Fatal(err)
		}
		if err := st.DecideEntry(ctx, adminUser.ID, user.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	peer, peerUser := login(peerEmail)
	admit(peerUser)
	member, memberUser := login("board-member@example.test")
	admit(memberUser)
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	const origin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, origin, previewOrigin, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	const key = "sk-proj-board-test-do-not-echo"
	const layout = `<style>#layout { display: grid; grid-template-columns: 1fr 1fr }</style><main id="layout"><section id="projects"></section><section id="members"></section></main><script src="./.cave/data.js"></script><script>cave.posts.list('projects').then(({items})=>{document.getElementById('projects').textContent = items.map(item=>item.title).join(', ');}); cave.data.list('members').then(({items})=>{document.getElementById('members').textContent = items.map(item=>item.alias).join(', ');});</script>`
	const manifest = `{"projects":{"label":"Projects"}}`
	const layoutPrompt = "Put a custom projects board next to the members list."
	layoutRun, layoutStep := false, 0
	defaults, overrides := 0, 0
	svc := chatrun.Service{Store: st, PreviewLink: pv.Link, Default: turnFunc(func(ctx context.Context, req ai.Request) (ai.Turn, error) {
		defaults++
		return ai.Fake{}.Turn(ctx, req)
	})}
	h := New(st, Config{AppURL: origin, PreviewURL: previewOrigin, PreviewLink: pv.Link, DefaultAIProfile: "fake", Chat: svc.ServeRun,
		providerFor: func(c aiCredential) ai.Provider {
			if c.value != key {
				t.Fatal("run did not select the signed-in admin's credential")
			}
			overrides++
			if !layoutRun {
				return ai.Fake{}
			}
			return turnFunc(func(_ context.Context, req ai.Request) (ai.Turn, error) {
				layoutStep++
				switch layoutStep {
				case 1:
					if !strings.Contains(req.ProjectContext, "entire page body") {
						t.Fatal("community layout guidance missing")
					}
					return ai.Turn{Calls: []ai.ToolCall{{ID: "inspect", Name: "inspect_page", Input: []byte(`{}`)}}}, nil
				case 2:
					result := req.Messages[len(req.Messages)-1].Content
					if !strings.Contains(result, `"members"`) || strings.Contains(result, `"projects"`) {
						t.Fatal("inspection should advertise members but no built-in projects dataset")
					}
					args, _ := json.Marshal(map[string]any{"changes": []map[string]string{
						{"op": "write", "path": "index.html", "content": layout},
						{"op": "write", "path": "boards.json", "content": manifest},
					}})
					return ai.Turn{Calls: []ai.ToolCall{{ID: "layout-edit", Name: "apply", Input: args}}}, nil
				default:
					return ai.Turn{Text: "The custom board and members list are side by side in your draft."}, nil
				}
			})
		}})
	request := func(cookie, method, path, format, payload, selection string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(payload))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", format)
		r.Header.Set("X-Cave-AI-Selection", selection)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String()+w.Header().Get("Location"), key) {
			t.Fatalf("%s %s: status %d, want %d and no credential leak", method, path, w.Code, status)
		}
		return w
	}
	get := func(cookie, path string, status int) string {
		return request(cookie, "GET", path, "", "", "", status).Body.String()
	}
	post := func(cookie, path string, form url.Values, status int) string {
		return request(cookie, "POST", path, "application/x-www-form-urlencoded", form.Encode(), "", status).Header().Get("Location")
	}
	const prompt = "Private admin draft test marker"
	run := func(cookie, path, selection string, status int) string {
		return request(cookie, "POST", path, "application/json", `{"prompt":"`+prompt+`"}`, selection, status).Body.String()
	}
	board := sharedPath(p.Slug)
	imageRequest := httptest.NewRequest("GET", origin+"/notifications", nil)
	imageRequest.Header.Set("Sec-Fetch-Dest", "image")
	imageRequest.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: admin})
	imageResponse := httptest.NewRecorder()
	h.ServeHTTP(imageResponse, imageRequest)
	if imageResponse.Code != 404 {
		t.Fatal("a revision background must not invoke trusted app routes")
	}
	const about = "Build together <b>offline</b>."
	fields := url.Values{"about": {about}}
	post("", board+"/about", fields, 401)
	post(member, board+"/about", fields, 403)
	post(peer, board+"/about", url.Values{"about": {strings.Repeat("中", 281)}}, 400)
	if got := post(peer, board+"/about", fields, 303); got != board+"?about=saved&panel=admin" {
		t.Fatalf("save About redirect = %q", got)
	}
	const newName = "Hacker House & Friends"
	nameForm := url.Values{"name": {"  Hacker House   & Friends  "}}
	post("", board+"/name", nameForm, 401)
	post(member, board+"/name", nameForm, 403)
	post(peer, board+"/name", url.Values{"name": {strings.Repeat("中", 61)}}, 400)
	if got := post(peer, board+"/name", nameForm, 303); got != board+"?name=saved&panel=admin" {
		t.Fatalf("save name redirect = %q", got)
	}
	// Saving the current name is allowed; it is not a conflict with itself.
	post(peer, board+"/name", url.Values{"name": {newName}}, 303)
	if renamed, err := st.GetPageBySlug(ctx, p.Slug); err != nil || renamed.ID != p.ID || renamed.LiveID != p.LiveID || renamed.Title != newName || renamed.About != about {
		t.Fatalf("rename did not preserve community identity, publication and description: %v", err)
	}
	adminPanel := get(peer, board+"?name=saved&panel=admin", 200)
	if !strings.Contains(adminPanel, `action="`+board+`/name"`) || !strings.Contains(adminPanel, `value="Hacker House &amp; Friends"`) || !strings.Contains(adminPanel, "Community name saved.") {
		t.Fatal("admin panel did not show the new name and confirmation")
	}
	// Seeding must not reset metadata edited by a community admin.
	if err := st.Seed(ctx, adminEmail); err != nil {
		t.Fatal(err)
	}
	if body := get("", "/directory", 200); !strings.Contains(body, `href="`+board+`">Hacker House &amp; Friends</a>`) || !strings.Contains(body, "Build together &lt;b&gt;offline&lt;/b&gt;.") || strings.Contains(body, about) {
		t.Fatal("directory should show the escaped metadata at the original URL")
	}
	get(peer, rootPath, 403) // A community admin is not a root admin.
	post(peer, rootPath+"/"+memberUser.ID, url.Values{"action": {"approve"}}, 403)
	if body := get(peer, adminPath, 403); strings.Contains(body, invitedRootEmail) {
		t.Fatal("a community admin could see private root admin emails")
	}
	_, rootRoster, _ := strings.Cut(get(admin, adminPath, 200), `id="root-admins-heading"`)
	rootRoster, _, _ = strings.Cut(rootRoster, `</section>`)
	for _, want := range []string{adminEmail, rootOnlyEmail, invitedRootEmail + " · Not yet a member", `href="/members/` + rootOnlyUser.ID + `"`} {
		if !strings.Contains(rootRoster, want) {
			t.Fatalf("root roster missing %q", want)
		}
	}
	if strings.Contains(rootRoster, peerEmail) {
		t.Fatal("a community-only admin appeared in the root roster")
	}
	if strings.Contains(get(rootOnly, board+"?panel=admin", 200), `id="community-admins-heading"`) {
		t.Fatal("root status alone granted access to the community admin roster")
	}
	// Every approved member edits from the community page the same way; only
	// admins get the Admin panel.
	guest := request("", "GET", board+"?panel=settings", "", "", "", 200)
	guestBoard := guest.Body.String()
	if csp := guest.Header().Get("Content-Security-Policy"); !strings.HasSuffix(csp, "frame-src "+previewOrigin+" https:") ||
		!strings.Contains(guestBoard, `id="cave-external-app"`) || !strings.Contains(guestBoard, `data-cave-preview`) {
		t.Fatal("public board should support guided HTTPS app embeds")
	}
	for _, private := range []string{`id="board-admin"`, `id="community-admins-heading"`, `id="board-ai-settings"`, "data-draft-frame", "chat-dock"} {
		if strings.Contains(guestBoard, private) {
			t.Fatalf("signed-out board exposed %s", private)
		}
	}
	memberBoard := get(member, board+"?panel=settings&view=draft", 200)
	if strings.Contains(memberBoard, `id="board-admin"`) || strings.Contains(memberBoard, `id="community-admins-heading"`) || !strings.Contains(memberBoard, `id="board-ai-settings"`) ||
		!strings.Contains(memberBoard, `<details class="chat-dock" open>`) || !strings.Contains(memberBoard, "data-draft-frame") ||
		!strings.Contains(memberBoard, "Cave demo") {
		t.Fatal("a member's board should have chat, draft preview and AI settings, but no Admin panel")
	}
	if got := post(member, "/pages/"+p.ID+"/threads?from=board", nil, 303); !strings.HasPrefix(got, board+"?thread=") || !strings.HasSuffix(got, "&view=draft") {
		t.Fatalf("member new chat redirect = %q", got)
	}
	memberThread, err := st.DefaultThread(ctx, p.ID, memberUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	run(member, board+threadPath(memberThread.ID)+"/run", "", 200) // No credential: the Cave default.
	run(member, "/shared/wrong"+threadPath(memberThread.ID)+"/run", "", 404)

	body := get(admin, board, 200)
	_, roster, _ := strings.Cut(body, `id="community-admins-heading"`)
	roster, _, _ = strings.Cut(roster, `</ul>`)
	for _, want := range []string{`href="/members/` + adminUser.ID + `"`, `href="/members/` + peerUser.ID + `">Board member</a>`} {
		if !strings.Contains(roster, want) {
			t.Fatalf("community roster missing %q", want)
		}
	}
	for _, unwanted := range []string{memberUser.ID, rootOnlyUser.ID, adminEmail, peerEmail, invitedRootEmail} {
		if strings.Contains(roster, unwanted) {
			t.Fatal("community roster exposed an unrelated account or private email")
		}
	}
	thread, err := st.DefaultThread(ctx, p.ID, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	adminRun := board + threadPath(thread.ID) + "/run"
	body = get(admin, board+"?view=draft", 200)
	for _, want := range []string{`id="board-admin"`, `id="board-ai-settings"`, `<details class="chat-dock" open>`, `action="` + adminRun + `"`, "data-draft-frame"} {
		if !strings.Contains(body, want) {
			t.Errorf("admin board missing %s", want)
		}
	}
	run(admin, adminRun, "", 200) // Admins follow the same provider rule as members.
	run(peer, adminRun, "", 404)
	get(peer, draftPath(p, thread.ID), 404)
	run(admin, "/shared/wrong"+threadPath(thread.ID)+"/run", "", 404)

	query := "?thread=" + thread.ID
	if got := post(admin, board+"/openai-key"+query, url.Values{"api_key": {key}}, 303); got != board+"?panel=settings&thread="+thread.ID+"&view=draft" {
		t.Fatalf("credential redirect = %q", got)
	}
	body = get(admin, board+"?panel=settings&thread="+thread.ID+"&view=draft", 200)
	_, tail, _ := strings.Cut(body, `data-ai-selection="`)
	selection, _, _ := strings.Cut(tail, `"`)
	if selection == "" || selection == defaultChatProvider || !strings.Contains(body, "data-auto-open") {
		t.Fatal("board did not reconnect the active chat to the saved credential")
	}
	if !strings.Contains(get(admin, personalPath+"?view=draft", 200), `data-ai-selection="`+selection+`"`) {
		t.Fatal("My Home did not use the same session credential")
	}
	peerBoard := get(peer, board+"?view=draft", 200)
	if strings.Contains(peerBoard, selection) || !strings.Contains(peerBoard, "Cave demo") {
		t.Fatal("credential leaked across admin sessions")
	}
	byokFrom := defaults
	if stream := run(admin, adminRun, selection, 200); !strings.Contains(stream, "event: preview_updated") || !strings.Contains(stream, "event: done") {
		t.Fatal("BYOK run did not update the draft and finish")
	}
	if overrides == 0 || defaults != byokFrom || byokFrom == 0 {
		t.Fatalf("admin chat selected override %d times, default %d times", overrides, defaults)
	}
	d, err := st.GetDraft(ctx, p.ID, adminUser.ID)
	if err != nil || d.BaseID == d.HeadID {
		t.Fatalf("admin draft was not changed: %v", err)
	}
	live, err := st.GetPage(ctx, p.ID)
	if err != nil || live.LiveID != p.LiveID {
		t.Fatalf("chat changed the live page: %v", err)
	}
	assertCanvas := func(body, srcPrefix string, private bool) {
		t.Helper()
		src := documentSource(t, body)
		if strings.Count(body, `data-cave-preview`) != 1 || !strings.HasPrefix(src, srcPrefix) ||
			private != strings.Contains(body, `data-draft-frame`) {
			t.Fatal("community canvas does not show the expected revision and visible label")
		}
	}
	privateBoard, otherBoard := get(admin, draftPath(p, thread.ID), 200), get(peer, board, 200)
	if !strings.Contains(privateBoard, prompt) || strings.Contains(otherBoard, prompt) {
		t.Fatal("chat transcript was not private to the editing admin")
	}
	liveURL := previewOrigin + "/live/hacker-house/" + p.LiveID + "/"
	assertCanvas(privateBoard, previewOrigin+"/p/"+p.ID+"."+d.HeadID+".", true)
	assertCanvas(otherBoard, liveURL, false)
	assertCanvas(get("", board, 200), liveURL, false)

	layoutRun = true
	stream := request(admin, "POST", adminRun, "application/json", `{"prompt":"`+layoutPrompt+`"}`, selection, 200).Body.String()
	layoutRun = false
	if layoutStep != 3 || !strings.Contains(stream, "event: preview_updated") || !strings.Contains(stream, "event: done") {
		t.Fatal("chat did not inspect the page and stream the layout edit")
	}
	d, err = st.GetDraft(ctx, p.ID, adminUser.ID)
	if err != nil || d.HeadID == d.BaseID {
		t.Fatalf("layout draft was not saved: %v", err)
	}
	assertDocument := func(body, framePrefix string, changed bool) string {
		t.Helper()
		src := documentSource(t, body)
		if !strings.HasPrefix(src, framePrefix) {
			t.Fatal("page must use an isolated document")
		}
		u, err := url.Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		read := func(path string) string {
			r := httptest.NewRequest("GET", path, nil)
			r.Host = "preview.example"
			w := httptest.NewRecorder()
			pv.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("document file status %d: %s", w.Code, w.Body.String())
			}
			return w.Body.String()
		}
		if file := read(u.Path); changed != strings.Contains(file, "grid-template-columns: 1fr 1fr") {
			t.Fatal("unexpected layout source for this revision")
		}
		prefix := strings.TrimSuffix(u.Path, "index.html")
		members := read(prefix + ".cave/data/members")
		if !strings.Contains(members, "/members/") || strings.Contains(members, adminEmail) {
			t.Fatal("roster is missing a profile or exposes private data")
		}
		if changed && read(prefix+".cave/data/posts/projects") != `{"items":[],"nextCursor":null}` {
			t.Fatal("custom projects board should start empty")
		}
		if !strings.Contains(read(strings.TrimSuffix(u.Path, "index.html")+".cave/data/page"), "offline") {
			t.Fatal("live page description missing")
		}
		return src
	}
	draftPrefix := previewOrigin + "/p/" + p.ID + "." + d.HeadID + "."
	assertDocument(get(admin, draftPath(p, thread.ID), 200), draftPrefix, true)
	if got := request(admin, "GET", editorPath(p.ID), "", "", "", 303).Header().Get("Location"); got != draftPath(p, "") {
		t.Fatalf("old editor URL did not redirect to the inline draft: %q", got)
	}
	assertDocument(get(peer, board, 200), liveURL, false)
	defaultView := get(admin, board, 200)
	assertCanvas(defaultView, liveURL, false)
	if !strings.Contains(defaultView, `href="`+draftPath(p, "")+`">Edit draft</a>`) || strings.Contains(defaultView, prompt) || strings.Contains(defaultView, d.HeadID) {
		t.Fatal("default board should link to the draft without exposing it")
	}
	publishedPath := board + "?view=published"
	if body := get(admin, draftPath(p, thread.ID), 200); !strings.Contains(body, `href="`+board+`">View published page</a>`) {
		t.Fatal("draft page lost its published view link")
	}
	get(admin, board+"/projects", 404)

	for _, cookie := range []string{admin, ""} {
		body := get(cookie, publishedPath+"&panel=admin&thread=ignored", 200)
		assertCanvas(body, liveURL, false)
		assertDocument(body, liveURL, false)
		for _, unwanted := range []string{prompt, d.HeadID, `data-draft-frame`, `id="board-admin"`, `id="board-ai-settings"`, `class="chat-dock"`, `class="board-edit"`, "Open shared-page editor"} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("published view exposed %q", unwanted)
			}
		}
	}
	form := url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "thread_id": {thread.ID}}
	if got := post(admin, "/pages/"+p.ID+"/draft/submit?from=board", form, 303); got != draftPath(p, thread.ID)+"&notice=submitted" {
		t.Fatalf("submit redirect = %q", got)
	}
	if !strings.Contains(get(peer, board, 200), d.HeadID) {
		t.Fatal("submitted revision did not reach the other admin's proposal queue")
	}
	queue, err := st.Proposals(ctx, p.ID)
	if err != nil || len(queue) != 1 {
		t.Fatalf("expected one pinned proposal: %v", err)
	}
	// Proposals are public; only admins see or use the decision.
	proposals := reviewPath(p.ID)
	if body := get("", board, 200); !strings.Contains(body, `href="`+proposals+`"`) {
		t.Fatal("the community page should link its public proposals")
	}
	if body := get("", proposals, 200); !strings.Contains(body, d.HeadID) || !strings.Contains(body, adminUser.DisplayAlias()) {
		t.Fatal("signed-out visitors should see each proposal and its author")
	}
	review := proposals + "/" + queue[0].ID
	remove := review + "/remove"
	if strings.Contains(get(admin, proposals, 200), remove) {
		t.Fatal("pending proposals must not show a remove button")
	}
	post(admin, remove, nil, 409)
	if body := get("", review, 200); strings.Contains(body, `value="approve"`) || !strings.Contains(body, "Waiting for an admin") {
		t.Fatal("a public proposal should show no decision to non-admins")
	}
	reviewBody := get(admin, review, 200)
	approve := strings.Index(reviewBody, `value="approve"`)
	if preview := strings.Index(reviewBody, `id="proposal-preview-title"`); approve < 0 || preview < 0 || approve >= preview {
		t.Fatal("admins should see the decision before the preview")
	}
	if !strings.Contains(reviewBody, `href="#proposal-diff-title"`) || !strings.Contains(reviewBody, `href="#proposal-decision"`) {
		t.Fatal("review should link between the decision and the changes")
	}
	assertDocument(reviewBody, draftPrefix, true)
	if strings.Contains(reviewBody, "data-draft-frame") || strings.Contains(reviewBody, "data-storage-page=") {
		t.Fatal("the pinned proposal preview should be read-only")
	}
	like := url.Values{"like": {"yes"}}
	comment := url.Values{"body": {"<b>Public feedback</b>"}}
	post("", review+"/like", like, 401)
	post("", review+"/comments", comment, 401)
	post(member, review+"/like", url.Values{"like": {"maybe"}}, 400)
	post(member, review+"/comments", url.Values{"body": {"   "}}, 400)
	if got := post(member, review+"/like?from=board&thread="+thread.ID, like, 303); got != review+"?from=board&thread="+thread.ID+"#discussion" {
		t.Fatalf("like did not return to the same discussion: %q", got)
	}
	post(member, review+"/like", like, 303) // Repeated POST should not count twice.
	post(member, review+"/comments", comment, 303)
	if body := get(member, review, 200); !strings.Contains(body, "Unlike") || !strings.Contains(body, "Likes: 1") || strings.Contains(body, "Hide comment") {
		t.Fatal("member vote state or permissions are wrong")
	}
	if body := get("", review, 200); !strings.Contains(body, "&lt;b&gt;Public feedback&lt;/b&gt;") || strings.Contains(body, "<b>Public feedback</b>") || !strings.Contains(body, "Go fullscreen") {
		t.Fatal("public review missing escaped feedback or fullscreen control")
	}
	if !strings.Contains(get("", proposals, 200), "Likes: 1") {
		t.Fatal("proposal list does not show the public like count")
	}
	if page, err := st.GetPage(ctx, p.ID); err != nil || page.LiveID != p.LiveID {
		t.Fatal("advisory vote or comment changed the live page", err)
	}
	comments, err := st.ProposalComments(ctx, p.ID, queue[0].ID, 20, 0)
	if err != nil || len(comments) != 1 {
		t.Fatalf("expected one scoped comment: %+v, %v", comments, err)
	}
	hide := review + "/comments/" + comments[0].ID + "/hide"
	post(member, hide, nil, 403)
	other, err := st.CreateCommunity(ctx, adminUser.ID, "Other Community", "Another community", map[string]string{"index.html": "<h1>Other Community</h1>"})
	if err != nil {
		t.Fatal(err)
	}
	post(peer, board+"/name", url.Values{"name": {"OTHER Community"}}, 409)
	if page, err := st.GetPage(ctx, p.ID); err != nil || page.Title != newName {
		t.Fatalf("duplicate rename changed the name: %v", err)
	}
	post(member, reviewPath(other.ID)+"/"+queue[0].ID+"/comments", comment, 404)
	oldDecision := url.Values{"decision": {"approve"}, "candidate_id": {d.HeadID}}
	post("", review, oldDecision, 401)
	original, err := st.Revision(ctx, p.ID, d.HeadID)
	if err != nil {
		t.Fatal(err)
	}
	original.Files["review-update.txt"] = "This edit needs a fresh review."
	updated, err := st.CommitAIEdit(ctx, d, original.Files, true)
	if err != nil {
		t.Fatal(err)
	}
	if body := get(admin, review, 200); !strings.Contains(body, `name="candidate_id" value="`+d.HeadID+`"`) || strings.Contains(body, "review-update.txt") {
		t.Fatal("private edits changed the proposal before resubmission")
	}
	form.Set("head_id", updated.ID)
	submitPath := "/pages/" + p.ID + "/draft/submit?from=board"
	post(admin, submitPath, form, 303)
	post(admin, submitPath, form, 409) // The exact revision is already submitted.
	queue, err = st.Proposals(ctx, p.ID)
	if err != nil || len(queue) != 1 || review != proposals+"/"+queue[0].ID || queue[0].CandidateID != updated.ID || queue[0].UpdatedAt.IsZero() {
		t.Fatalf("resubmission did not update the same proposal: %+v, %v", queue, err)
	}
	if body := get(admin, review, 200); !strings.Contains(body, `name="candidate_id" value="`+updated.ID+`"`) ||
		!strings.Contains(body, "review-update.txt") || !strings.Contains(body, "Likes: 1") || !strings.Contains(body, "Public feedback") {
		t.Fatal("updated proposal lost its new preview or existing discussion")
	}
	if body := request(admin, "POST", review, "application/x-www-form-urlencoded", oldDecision.Encode(), "", 409).Body.String(); !strings.Contains(body, "This proposal changed since you opened it") {
		t.Fatal("an admin's previously opened approval did not ask for a new review")
	}
	oldDecision.Set("decision", "reject")
	post(admin, review, oldDecision, 409)
	post(admin, review, url.Values{"decision": {"approve"}}, 400)
	if page, err := st.GetPage(ctx, p.ID); err != nil || page.LiveID != p.LiveID {
		t.Fatal("an old review or resubmission changed the live page", err)
	}
	post(admin, review, url.Values{"decision": {"approve"}, "candidate_id": {updated.ID}}, 303)
	assertDocument(get("", publishedPath, 200), previewOrigin+"/live/hacker-house/"+updated.ID+"/", true)
	if body := get("", review, 200); !strings.Contains(body, "Likes: 1") || !strings.Contains(body, "Public feedback") {
		t.Fatal("discussion did not survive approval")
	}
	post(member, review+"/like", url.Values{"like": {"no"}}, 303)
	post(admin, hide, nil, 303)
	if body := get("", review, 200); !strings.Contains(body, "Likes: 0") || strings.Contains(body, "Public feedback") {
		t.Fatal("unlike or moderation did not update the public discussion")
	}
	before := defaults
	if body := run(member, board+threadPath(memberThread.ID)+"/run", "", 412); !strings.Contains(body, "Your draft is out of date") || defaults != before {
		t.Fatal("stale draft was not blocked before invoking the provider")
	}
	post(admin, board+"/openai-key/remove"+query, nil, 303)
	if body := run(admin, adminRun, selection, 412); !strings.Contains(body, "Your AI provider changed") {
		t.Fatal("removing the credential did not block further runs")
	}

	fresh, err := st.GetDraft(ctx, p.ID, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := st.CommitAIEdit(ctx, fresh, map[string]string{"index.html": "A rejected version"}, true)
	if err != nil {
		t.Fatal(err)
	}
	fresh.HeadID = next.ID
	rejected, err := st.Submit(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	rejectedPath := proposals + "/" + rejected.ID
	post(admin, rejectedPath, url.Values{"decision": {"reject"}, "candidate_id": {next.ID}}, 303)
	for _, path := range []string{review, rejectedPath} {
		action := path + "/remove"
		if body := get(peer, proposals, 200); !strings.Contains(body, `action="`+action+`"`) || !strings.Contains(body, `aria-label="Remove proposal" title="Remove proposal">×`) {
			t.Fatal("decided proposal is missing the community admin's remove button")
		}
		if strings.Contains(get(member, proposals, 200), action) || strings.Contains(get("", proposals, 200), action) {
			t.Fatal("non-admin saw a proposal remove button")
		}
		post("", action, nil, 401)
		post(member, action, nil, 403)
		post(rootOnly, action, nil, 403)
		if got := post(peer, action, nil, 303); got != proposals {
			t.Fatalf("remove redirect = %q", got)
		}
		get("", path, 404)
		post(member, path+"/comments", comment, 404)
		post(peer, action, nil, 404)
	}
	if body := get("", proposals, 200); !strings.Contains(body, "No proposals yet.") || strings.Contains(body, updated.ID) || strings.Contains(body, next.ID) {
		t.Fatal("removed proposals still appear in the public list")
	}
	assertDocument(get("", publishedPath, 200), previewOrigin+"/live/hacker-house/"+updated.ID+"/", true)
}

func TestCreateCommunityPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	if err := st.Seed(ctx, ""); err != nil {
		t.Fatal(err)
	}
	login := func(email string, join bool) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
		if err == nil && join {
			err = submitFixtureEntry(ctx, st, u.ID, "Founder", "Starts things", "en", store.EntryOptions{})
		}
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	founder, founderUser := login("founder@example.test", true)
	applicant, _ := login("applicant@example.test", false)
	const origin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, origin, previewOrigin, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, PreviewURL: previewOrigin, PreviewLink: pv.Link})
	request := func(cookie, method, path string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	create := func(cookie, name, about string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return request(cookie, "POST", newCommunityPath, url.Values{"name": {name}, "about": {about}}, status)
	}
	const link = `href="/directory/new"`
	if !strings.Contains(request(founder, "GET", personalPath, nil, 200).Body.String(), link) ||
		strings.Contains(request(founder, "GET", "/directory", nil, 200).Body.String(), link) {
		t.Fatal("Create community should be linked from My Home only")
	}
	request(founder, "GET", newCommunityPath, nil, 200)
	create("", "Rust Club", "Systems hacking.", 401)
	create(applicant, "Rust Club", "Systems hacking.", 403)
	create(founder, "", "Systems hacking.", 400)

	if got := create(founder, "  Rust   Club ", "Systems <b>hacking</b>.", 303).Header().Get("Location"); got != "/shared/rust-club" {
		t.Fatalf("create redirect = %q", got)
	}
	p, err := st.GetPageBySlug(ctx, "rust-club")
	if err != nil || p.Kind != "shared" || p.Title != "Rust Club" || p.About != "Systems <b>hacking</b>." {
		t.Fatalf("created page = %+v, %v", p, err)
	}
	if admin, err := st.IsAdmin(ctx, p.ID, founderUser.ID); err != nil || !admin {
		t.Fatalf("creator is not the page admin: %v", err)
	}
	if board := request(founder, "GET", "/shared/rust-club", nil, 200).Body.String(); !strings.Contains(board, `id="board-admin"`) ||
		!strings.Contains(board, `class="community-canvas"`) || !strings.Contains(board, `src="`+previewOrigin+`/live/rust-club/`+p.LiveID+`/#cave-storage=`) ||
		!strings.Contains(board, `Systems &lt;b&gt;hacking&lt;/b&gt;.`) {
		t.Fatal("a new community should have an Admin panel, the same document, and admin access to About")
	}
	if !strings.Contains(request("", "GET", "/directory", nil, 200).Body.String(), `href="/shared/rust-club">Rust Club</a>`) {
		t.Fatal("Communities should list the new community")
	}
	r := httptest.NewRequest("GET", "/live/rust-club/", nil)
	r.Host = "preview.example"
	w := httptest.NewRecorder()
	pv.ServeHTTP(w, r)
	if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, `data-cave-canvas></section>`) || !strings.Contains(body, `data-cave-field="about"`) ||
		strings.Contains(body, "Systems") || !strings.Contains(body, `./.cave/data.js`) {
		t.Fatalf("community should start with a blank canvas and editable live slots: HTTP %d %q", w.Code, body)
	}
	r = httptest.NewRequest("GET", "/live/rust-club/style.css", nil)
	r.Host = "preview.example"
	w = httptest.NewRecorder()
	if pv.ServeHTTP(w, r); w.Code != http.StatusNotFound {
		t.Fatalf("starter page should not have a custom stylesheet: HTTP %d", w.Code)
	}

	if body := create(founder, "rust club", "Again.", 400).Body.String(); !strings.Contains(body, "already exists") {
		t.Fatal("duplicate names should be rejected, ignoring case")
	}
	for name, pattern := range map[string]string{"Rust-Club!": `^/shared/rust-club-[a-z2-7]{6}$`, "北京黑客": `^/shared/community-[a-z2-7]{6}$`} {
		got := create(founder, name, "Another group.", 303).Header().Get("Location")
		if !regexp.MustCompile(pattern).MatchString(got) {
			t.Errorf("%s: redirect %q does not match %s", name, got, pattern)
		}
	}

	// A failure after charging quota must roll back the charge and the page.
	if _, err := st.CreateCommunity(ctx, founderUser.ID, "Broken starter", "No index.", nil); err == nil {
		t.Fatal("creation with invalid starter files succeeded")
	}
	if _, err := st.GetPageBySlug(ctx, "broken-starter"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed creation left a page: %v", err)
	}

	// The founder already has three creations. Race four distinct requests
	// against the two remaining slots without assuming which ones win.
	results := make(chan int, 4)
	ready := make(chan struct{})
	for i := range cap(results) {
		go func() {
			<-ready
			form := url.Values{"name": {fmt.Sprintf("Parallel group %d", i)}, "about": {"Another group."}}
			r := httptest.NewRequest(http.MethodPost, origin+newCommunityPath, strings.NewReader(form.Encode()))
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: founder})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			results <- w.Code
		}()
	}
	close(ready)
	counts := map[int]int{}
	for range cap(results) {
		counts[<-results]++
	}
	if counts[303] != 2 || counts[429] != 2 {
		t.Fatalf("concurrent community creation status counts = %v, want two 303s and two 429s", counts)
	}
	if err := st.ProposeDeletion(ctx, p.ID, founderUser.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := st.SettleDeletions(ctx, time.Now().UTC().Add(store.DeletionWeek+time.Minute)); n != 1 || err != nil {
		t.Fatalf("settle deletion = %d, %v", n, err)
	}
	if body := create(founder, "Rust Club", "Try again.", 429).Body.String(); !strings.Contains(body, "Monday at 00:00 UTC") {
		t.Fatal("the quota response should explain the reset")
	}
	other, _ := login("other-founder@example.test", true)
	create(other, "Rust Club", "Another member has their own quota.", 303)
}

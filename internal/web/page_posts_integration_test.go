package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestPagePostsPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin, previews, adminEmail = "https://cave.example", "https://preview.example", "boards-admin@cave.test"
	if err := st.Seed(ctx, adminEmail); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRootAdmins(ctx, []string{adminEmail}); err != nil {
		t.Fatal(err)
	}
	member := func(email, alias string, admit bool) (store.User, string) {
		t.Helper()
		now := time.Now().UTC()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if admit && !u.Approved {
			if err := submitFixtureEntry(ctx, st, u.ID, alias, "Test account", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return u, token
	}
	admin, adminToken := member(adminEmail, "Admin", true)
	author, authorToken := member("author@cave.test", "Test Author", true)
	_, peerToken := member("peer@cave.test", "Test Peer", true)
	_, pendingToken := member("waiting@cave.test", "Pending", false)
	p, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	pv, err := preview.New(st, origin, previews, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, PreviewURL: previews, PreviewLink: pv.Link})
	api := func(id, key string) string { return "/api/pages/" + id + "/posts/" + key }
	request := func(method, route, token, requestOrigin, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+route, strings.NewReader(body))
		if token != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: token})
		}
		r.Header.Set("Origin", requestOrigin)
		r.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(body, "confirm=") {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d want %d: %s", method, route, w.Code, want, w.Body.String())
		}
		return w
	}
	live := func(slug, key string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/live/"+slug+"/.cave/data/posts/"+key, nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("live %s/%s: %d want %d: %s", slug, key, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	prepare := func(token, endpoint, input string, want int) string {
		t.Helper()
		w := request("POST", endpoint+"/prepare", token, origin, input, want)
		if want != 200 {
			return ""
		}
		var result struct{ Payload json.RawMessage }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Payload) == 0 {
			t.Fatalf("prepare response: %q (%v)", w.Body.String(), err)
		}
		return string(result.Payload)
	}
	post := func(token string, page store.Page, key, fields string, want int) string {
		t.Helper()
		endpoint := api(page.ID, key)
		payload := prepare(token, endpoint, `{"action":"publish","revision":"`+page.PublicRevisionID()+`","content":{`+fields+`}}`, want)
		if want != 200 {
			return ""
		}
		var result struct{ ID string }
		w := request("POST", endpoint+"/commit", token, origin, payload, 200)
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !revisionID(result.ID) {
			t.Fatalf("post response: %q (%v)", w.Body.String(), err)
		}
		return result.ID
	}
	const manifest = `{"ideas":{"label":"Ideas"},"offers":{"label":"Offers","fields":[{"key":"role","label":"Role","required":true}]}}`
	draft, err := st.GetDraft(ctx, p.ID, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := st.CommitAIEdit(ctx, draft, map[string]string{"index.html": "<p>Test canvas</p>", "boards.json": manifest}, true)
	if err != nil {
		t.Fatal(err)
	}
	request("GET", api(p.ID, "ideas")+"/access", authorToken, origin, "", 404)
	simulation := `{"action":"publish","revision":"` + rev.ID + `","content":{"body":"Not public"}}`
	request("POST", api(p.ID, "ideas")+"/simulate", authorToken, origin, simulation, 403)
	if got := request("POST", api(p.ID, "ideas")+"/simulate", adminToken, origin, simulation, 200).Body.String(); !strings.Contains(got, `"status":"simulated"`) {
		t.Fatal(got)
	}
	request("POST", api(p.ID, "ideas")+"/commit", adminToken, origin, simulation, 403)
	live(p.Slug, "ideas", 404)
	draft, err = st.GetDraft(ctx, p.ID, admin.ID)
	if err != nil || draft.HeadID != rev.ID {
		t.Fatalf("saved draft: %+v %v", draft, err)
	}
	proposal, err := st.Submit(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Decide(ctx, p.ID, proposal.ID, admin.ID, proposal.CandidateID, true); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetPage(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := request("GET", api(p.ID, "ideas")+"/access", "", origin, "", 200).Body.String(); !strings.Contains(got, `"canPublish":false`) {
		t.Fatal(got)
	}
	request("POST", api(p.ID, "ideas")+"/prepare", authorToken, "null", `{}`, 403)
	post("", current, "ideas", `"body":"Anonymous"`, 401)
	post(pendingToken, current, "ideas", `"body":"Pending"`, 403)
	post(authorToken, p, "ideas", `"body":"Stale"`, 409)
	post(authorToken, current, "offers", `"body":"Missing required field"`, 400)
	post(authorToken, current, "ideas", `"body":"Unknown field","fields":{"private":"forged"}`, 400)
	post(authorToken, current, "ideas", `"body":"Spoof author","authorId":"`+admin.ID+`"`, 400)
	post(authorToken, current, "forum", `"title":"Wrong board","body":"Nope"`, 404)
	idea := post(authorToken, current, "ideas", `"body":"An idea"`, 200)
	offer := post(authorToken, current, "offers", `"body":"An offer","fields":{"role":"Designer"}`, 200)
	shown := live(p.Slug, "ideas", 200)
	if !strings.Contains(shown, `"body":"An idea"`) || !strings.Contains(shown, `"alias":"Test Author"`) || strings.Contains(shown, "An offer") || strings.Contains(shown, "@cave.test") {
		t.Fatal(shown)
	}
	project := post(authorToken, current, "projects", `"title":"Real project","body":"A description","fields":{"needs":"Help","contact":"https://example.test"}`, 200)
	projects, err := st.Projects(ctx, p.ID, false)
	if err != nil || len(projects) != 1 || projects[0].ID != project || projects[0].AuthorID != author.ID {
		t.Fatalf("legacy project: %+v %v", projects, err)
	}
	forum, err := st.GetPageBySlug(ctx, store.ForumSlug)
	if err != nil {
		t.Fatal(err)
	}
	forumPost := post(authorToken, forum, "forum", `"title":"Real thread","body":"A discussion"`, 200)
	if record, err := st.ForumPost(ctx, forum.ID, "", forumPost); err != nil || record.Author.ID != author.ID {
		t.Fatalf("legacy forum: %+v %v", record, err)
	}
	endpoint := api(p.ID, "projects")
	access := endpoint + "/access?ids=" + project
	for _, tc := range []struct{ token, flags string }{{authorToken, `"edit":true,"delete":true,"hide":false`}, {adminToken, `"edit":false,"delete":false,"hide":true`}, {peerToken, `"edit":false,"delete":false,"hide":false`}} {
		if got := request("GET", access, tc.token, origin, "", 200).Body.String(); !strings.Contains(got, tc.flags) || strings.Contains(got, author.ID) {
			t.Fatal(got)
		}
	}
	remove := `"action":"delete","id":"` + project + `"`
	if got := request("POST", endpoint+"/prepare", authorToken, origin, `{`+remove+`}`, 200).Body.String(); !strings.Contains(got, `"target":{"title":"Real project","body":"A description","alias":"Test Author"`) {
		t.Fatal(got)
	}
	pending := prepare(authorToken, endpoint, `{"action":"publish","content":{"title":"Confirmation","body":"Check identity","fields":{"needs":"Help","contact":"https://example.test"}}}`, 200)
	request("POST", endpoint+"/commit", peerToken, origin, pending, 403)
	request("POST", endpoint+"/commit", authorToken, origin, strings.Replace(pending, "Check identity", "Tampered", 1), 403)
	command := func(token string, page store.Page, key, fields string, want int) {
		t.Helper()
		endpoint := api(page.ID, key)
		payload := prepare(token, endpoint, `{"revision":"`+page.PublicRevisionID()+`",`+fields+`}`, want)
		if want == 200 {
			request("POST", endpoint+"/commit", token, origin, payload, 200)
		}
	}
	command(adminToken, current, "projects", remove, 403)
	command(authorToken, forum, "projects", remove, 404)
	edit := `"action":"edit","id":"` + project + `","content":{"title":"Edited project","body":"A description","fields":{"needs":"Help","contact":"https://example.test"}}`
	command(adminToken, current, "projects", edit, 403)
	command(authorToken, current, "projects", edit, 200)
	if !strings.Contains(live(p.Slug, "projects", 200), "Edited project") {
		t.Fatal("missing edited record")
	}
	hideProject := `"action":"hide","id":"` + project + `"`
	command(peerToken, current, "projects", hideProject, 403)
	command(adminToken, current, "projects", hideProject, 200)
	if strings.Contains(live(p.Slug, "projects", 200), "Edited project") {
		t.Fatal("hidden record is public")
	}
	command(authorToken, current, "projects", remove, 200)
	command(authorToken, forum, "forum", `"action":"delete","id":"`+forumPost+`"`, 200)
	command(authorToken, current, "ideas", `"action":"delete","id":"`+offer+`"`, 404)
	command(authorToken, current, "offers", `"action":"delete","id":"`+offer+`"`, 200)

	manage := pagePostsPath(p.ID)
	if got := request("GET", manage, peerToken, origin, "", 200).Body.String(); strings.Contains(got, "An idea") {
		t.Fatal("another member sees management controls for the post")
	}
	if got := request("GET", manage, adminToken, origin, "", 200).Body.String(); !strings.Contains(got, "An idea") {
		t.Fatal("admin cannot see the post", got)
	}
	hide := manage + "/ideas/" + idea + "/hide"
	request("POST", hide, peerToken, origin, "confirm=hide", 404)
	request("POST", hide, adminToken, origin, "confirm=hide", 303)
	if got := live(p.Slug, "ideas", 200); got != "{\"items\":[],\"nextCursor\":null}" {
		t.Fatal(got)
	}

	personal, err := st.PersonalPage(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	draft, err = st.GetDraft(ctx, personal.ID, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	rev, err = st.CommitAIEdit(ctx, draft, map[string]string{"index.html": "<p>Home canvas</p>", "boards.json": manifest}, true)
	if err != nil {
		t.Fatal(err)
	}
	request("GET", api(personal.ID, "ideas")+"/access", peerToken, origin, "", 404)
	draft.HeadID = rev.ID
	if err := st.PublishPersonal(ctx, draft, ""); err != nil {
		t.Fatal(err)
	}
	draft, err = st.GetDraft(ctx, personal.ID, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	personal.PublishedID = rev.ID
	guest := post(peerToken, personal, "ideas", `"body":"A homepage guest post"`, 200)
	if got := live(p.Slug, "ideas", 200); strings.Contains(got, "guest post") {
		t.Fatalf("same board name leaked across pages: %s", got)
	}
	if got := live(personal.Slug, "ideas", 200); !strings.Contains(got, "A homepage guest post") {
		t.Fatalf("missing homepage post: %s", got)
	}
	request("POST", pagePostsPath(personal.ID)+"/ideas/"+guest+"/hide", authorToken, origin, "confirm=hide", 303)
	withoutBoard, err := st.CommitAIEdit(ctx, draft, map[string]string{"index.html": "<p>Home without a board</p>"}, true)
	if err != nil {
		t.Fatal(err)
	}
	draft.HeadID = withoutBoard.ID
	if err := st.PublishPersonal(ctx, draft, rev.ID); err != nil {
		t.Fatal(err)
	}
	live(personal.Slug, "ideas", 404)
}

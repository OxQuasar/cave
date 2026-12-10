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
		if err := st.CreateLogin(ctx, email, []byte(email), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, []byte(email), hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if admit && !u.Approved {
			if err := st.SubmitEntry(ctx, u.ID, alias, "Test account", "en", store.EntryOptions{}); err != nil {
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
	post := func(token string, page store.Page, key, fields string, want int) string {
		t.Helper()
		var result struct{ ID string }
		w := request("POST", api(page.ID, key), token, origin, `{"revision":"`+page.PublicRevisionID()+`",`+fields+`}`, want)
		if want == 201 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !revisionID(result.ID) {
				t.Fatalf("post response: %q (%v)", w.Body.String(), err)
			}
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
	request("GET", api(p.ID, "ideas"), authorToken, origin, "", 404)
	live(p.Slug, "ideas", 404)
	draft, err = st.GetDraft(ctx, p.ID, admin.ID)
	if err != nil || draft.HeadID != rev.ID {
		t.Fatalf("saved draft: %+v %v", draft, err)
	}
	proposal, err := st.Submit(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Decide(ctx, p.ID, proposal.ID, admin.ID, true); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetPage(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	request("GET", api(p.ID, "ideas"), "", origin, "", 401)
	request("GET", api(p.ID, "ideas"), pendingToken, origin, "", 403)
	meta := request("GET", api(p.ID, "ideas"), authorToken, origin, "", 200).Body.String()
	if !strings.Contains(meta, `"label":"Ideas"`) || !strings.Contains(meta, current.LiveID) {
		t.Fatal(meta)
	}
	request("POST", api(p.ID, "ideas"), authorToken, "null", `{}`, 403)
	post("", current, "ideas", `"body":"Anonymous"`, 401)
	post(pendingToken, current, "ideas", `"body":"Pending"`, 403)
	post(authorToken, p, "ideas", `"body":"Stale"`, 409)
	post(authorToken, current, "offers", `"body":"Missing required field"`, 400)
	post(authorToken, current, "ideas", `"body":"Unknown field","fields":{"private":"forged"}`, 400)
	post(authorToken, current, "ideas", `"body":"Spoof author","authorId":"`+admin.ID+`"`, 400)
	post(authorToken, current, "forum", `"title":"Wrong board","body":"Nope"`, 404)
	idea := post(authorToken, current, "ideas", `"body":"An idea"`, 201)
	offer := post(authorToken, current, "offers", `"body":"An offer","fields":{"role":"Designer"}`, 201)
	shown := live(p.Slug, "ideas", 200)
	if !strings.Contains(shown, `"body":"An idea"`) || !strings.Contains(shown, `"alias":"Test Author"`) || strings.Contains(shown, "An offer") || strings.Contains(shown, "@cave.test") {
		t.Fatal(shown)
	}
	project := post(authorToken, current, "projects", `"title":"Real project","body":"A description","fields":{"needs":"Help","contact":"https://example.test"}`, 201)
	projects, err := st.Projects(ctx, p.ID, false)
	if err != nil || len(projects) != 1 || projects[0].ID != project || projects[0].AuthorID != author.ID {
		t.Fatalf("legacy project: %+v %v", projects, err)
	}
	forum, err := st.GetPageBySlug(ctx, store.ForumSlug)
	if err != nil {
		t.Fatal(err)
	}
	forumPost := post(authorToken, forum, "forum", `"title":"Real thread","body":"A discussion"`, 201)
	if record, err := st.ForumPost(ctx, forum.ID, "", forumPost); err != nil || record.Author.ID != author.ID {
		t.Fatalf("legacy forum: %+v %v", record, err)
	}
	projectBoard := "/shared/" + p.Slug + "/projects"
	if got := request("GET", projectBoard, authorToken, origin, "", 200).Body.String(); !strings.Contains(got, "Posted by Test Author") || !strings.Contains(got, "Delete my post") {
		t.Fatal("missing project attribution or owner control", got)
	}
	if got := request("GET", projectBoard, adminToken, origin, "", 200).Body.String(); strings.Contains(got, "Delete my post") || !strings.Contains(got, "Hide from public board") {
		t.Fatal("admin must only see moderation on someone else's project", got)
	}
	projectDelete := api(p.ID, "projects") + "/" + project + "/delete"
	request("GET", projectDelete, "", origin, "", 401)
	request("GET", projectDelete, adminToken, origin, "", 404)
	if got := request("GET", projectDelete, authorToken, origin, "", 200).Body.String(); !strings.Contains(got, `"summary":"Real project"`) {
		t.Fatal(got)
	}
	request("POST", projectDelete, authorToken, "null", `{"confirm":true}`, 403)
	request("POST", projectDelete, authorToken, origin, `{}`, 400)
	request("POST", projectDelete, adminToken, origin, `{"confirm":true}`, 404)
	request("POST", projectBoard+"/"+project+"/delete", peerToken, origin, "confirm=delete", 404)
	request("POST", api(forum.ID, "projects")+"/"+project+"/delete", authorToken, origin, `{"confirm":true}`, 404)
	request("POST", projectBoard+"/"+project+"/delete", authorToken, origin, "confirm=delete", 303)
	if got := live(p.Slug, "projects", 200); strings.Contains(got, "Real project") {
		t.Fatal(got)
	}
	request("POST", api(forum.ID, "forum")+"/"+forumPost+"/delete", authorToken, origin, `{"confirm":true}`, 200)
	if got := live(forum.Slug, "forum", 200); strings.Contains(got, "Real thread") {
		t.Fatal(got)
	}
	request("POST", api(p.ID, "ideas")+"/"+offer+"/delete", authorToken, origin, `{"confirm":true}`, 404)
	request("POST", api(p.ID, "offers")+"/"+offer+"/delete", authorToken, origin, `{"confirm":true}`, 200)
	if got := live(p.Slug, "offers", 200); strings.Contains(got, "An offer") {
		t.Fatal(got)
	}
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
	request("GET", api(personal.ID, "ideas"), peerToken, origin, "", 404)
	draft.HeadID = rev.ID
	if err := st.SetPersonalPublication(ctx, personal.ID, author.ID, "", &draft); err != nil {
		t.Fatal(err)
	}
	personal.PublishedID = rev.ID
	guest := post(peerToken, personal, "ideas", `"body":"A homepage guest post"`, 201)
	if got := live(p.Slug, "ideas", 200); strings.Contains(got, "guest post") {
		t.Fatalf("same board name leaked across pages: %s", got)
	}
	if got := live(personal.Slug, "ideas", 200); !strings.Contains(got, "A homepage guest post") {
		t.Fatalf("missing homepage post: %s", got)
	}
	request("POST", pagePostsPath(personal.ID)+"/ideas/"+guest+"/hide", authorToken, origin, "confirm=hide", 303)
	if err := st.SetPersonalPublication(ctx, personal.ID, author.ID, rev.ID, nil); err != nil {
		t.Fatal(err)
	}
	live(personal.Slug, "ideas", 404)
}

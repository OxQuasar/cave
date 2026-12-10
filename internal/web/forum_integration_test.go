package web

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestForumSystemPagePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const (
		origin     = "https://app.example"
		previewURL = "https://preview.example"
		moderator  = "moderator@cave.test"
		root       = "root@cave.test"
	)
	if err := st.Seed(ctx, moderator); err != nil {
		t.Fatal(err)
	}
	p, err := st.GetPageBySlug(ctx, store.ForumSlug)
	if err != nil || p.Kind != "system" || p.LiveID != "" {
		t.Fatalf("fresh Forum must be revisionless: %+v, %v", p, err)
	}
	if err := st.Seed(ctx, moderator); err != nil {
		t.Fatal(err)
	}
	if seeded, err := st.GetPageBySlug(ctx, store.ForumSlug); err != nil || seeded != p {
		t.Fatalf("reseed changed Forum: %+v, %v", seeded, err)
	}
	if err := st.SetRootAdmins(ctx, []string{root}); err != nil {
		t.Fatal(err)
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
		if !u.Approved {
			if err := submitFixtureEntry(ctx, st, u.ID, "Forum tester", "Test member", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return cookie, u
	}
	modCookie, mod := login(moderator)
	rootCookie, rootUser := login(root)
	memberCookie, member := login("member@cave.test")
	if mod.RootAdmin || !rootUser.RootAdmin {
		t.Fatal("fixture must exercise separate Forum and site-wide grants")
	}
	pv, err := preview.New(st, origin, previewURL, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, PreviewURL: previewURL, PreviewLink: pv.Link})
	request := func(method, path, cookie string, form url.Values, status int) *httptest.ResponseRecorder {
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
			t.Fatalf("%s %s: got %d, want %d: %.512s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	if got := request("GET", "/shared/forum?view=draft", "", nil, 308).Header().Get("Location"); got != forumPath {
		t.Fatalf("legacy Forum redirect: %q", got)
	}
	for _, path := range []string{"/live/forum/", "/live/forum/" + p.ID + "/"} {
		w := httptest.NewRecorder()
		pv.ServeHTTP(w, httptest.NewRequest("GET", previewURL+path, nil))
		if w.Code != 404 {
			t.Fatalf("preview %s: got %d, want 404", path, w.Code)
		}
	}
	form := url.Values{"title": {"First discussion"}, "body": {"A public post"}}
	thread := request("POST", forumPath+"/posts", memberCookie, form, 303).Header().Get("Location")
	if !strings.HasPrefix(thread, forumPath+"/") || !revisionID(strings.TrimPrefix(thread, forumPath+"/")) {
		t.Fatalf("post did not redirect to its thread: %q", thread)
	}
	for _, path := range []string{forumPath, forumPath + "/discussions"} {
		for _, cookie := range []string{"", memberCookie, modCookie} {
			body := request("GET", path+"?view=draft", cookie, nil, 200).Body.String()
			if !strings.Contains(body, `href="/static/forum.css"`) || !strings.Contains(body, `href="`+thread+`"`) ||
				strings.Contains(body, "<iframe") || strings.Contains(body, "/static/editor.js") || strings.Contains(body, "Edit draft") ||
				strings.Contains(body, "Review page proposals") || strings.Contains(body, `action="/forum/posts"`) != (cookie != "") {
				t.Fatal("Forum must show the native list without editor controls, and only members can post")
			}
		}
	}
	for range forumPageSize {
		if _, err := st.AddForumPost(ctx, p.ID, member.ID, "Newer discussion", "A public post"); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{forumPath, forumPath + "/discussions"} {
		next := path + "?offset=20"
		if body := request("GET", path, "", nil, 200).Body.String(); !strings.Contains(body, `href="`+next+`"`) || strings.Contains(body, form.Get("title")) {
			t.Fatalf("%s should paginate the oldest post off the first page", path)
		}
		if body := request("GET", next, "", nil, 200).Body.String(); !strings.Contains(body, form.Get("title")) {
			t.Fatalf("%s should show the oldest post", next)
		}
	}
	for _, cookie := range []string{memberCookie, modCookie} {
		page := "/pages/" + p.ID
		for _, suffix := range []string{"/editor", "/threads", "/proposals", "/source/draft", "/source/published"} {
			request("GET", page+suffix, cookie, nil, 404)
		}
		for _, suffix := range []string{"/draft/submit", "/draft/apply", "/draft/cancel", "/draft/rebase", "/threads", "/images"} {
			request("POST", page+suffix, cookie, nil, 404)
		}
		request("POST", "/shared/forum/agent/pair", cookie, nil, 404)
	}
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	var created bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM revisions WHERE page_id=$1)
		OR EXISTS (SELECT 1 FROM drafts WHERE page_id=$1)`, p.ID).Scan(&created); err != nil || created {
		t.Fatalf("the Forum created generated page state: %t, %v", created, err)
	}
	if body := request("GET", thread, modCookie, nil, 200).Body.String(); !strings.Contains(body, "Hide post") {
		t.Fatal("Forum moderator did not get moderation controls")
	}
	request("POST", thread+"/hide", rootCookie, nil, 403)
	request("POST", thread+"/hide", memberCookie, nil, 403)
	request("POST", thread+"/hide", modCookie, nil, 303)
	request("GET", thread, "", nil, 404)
}

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/preview"
)

func TestCommunityMembershipPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const (
		origin    = "https://cave.example"
		path      = "/shared/hacker-house"
		roster    = path + "/members"
		join      = path + "/join"
		anchor    = roster + "#community-membership"
		next      = "community:hacker-house"
		adminMail = "owner@cave.test"
		otherMail = "visitor@cave.test"
	)
	if err := st.SetRootAdmins(ctx, []string{adminMail}); err != nil {
		t.Fatal(err)
	}
	if err := st.Seed(ctx, adminMail); err != nil {
		t.Fatal(err)
	}
	var mailLink string
	h := New(st, Config{AppURL: origin, PreviewURL: "https://preview.example", Mailer: func(_, _, body string) error {
		lines := strings.Split(strings.TrimSpace(body), "\n")
		mailLink = lines[len(lines)-1]
		return nil
	}})
	pv, err := preview.New(st, origin, "https://preview.example", bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	rosterData := func(slug string, want string, present bool) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/live/"+slug+"/.cave/data/members", nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), want) != present || strings.Contains(w.Body.String(), "@cave.test") {
			t.Fatalf("unexpected public roster data for %s: %d %s", slug, w.Code, w.Body)
		}
	}
	request := func(path string, cookie *http.Cookie, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodGet
		if form != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if form != nil {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: want %d, got %d: %.400s", method, path, want, w.Code, w.Body.String())
		}
		return w
	}
	redirect := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		if got := w.Header().Get("Location"); got != want {
			t.Fatalf("redirect to %q, want %q", got, want)
		}
	}
	checkBody := func(w *httptest.ResponseRecorder, contains bool, terms ...string) {
		t.Helper()
		for _, term := range terms {
			if strings.Contains(w.Body.String(), term) != contains {
				t.Errorf("roster/flow: expected presence of %q: %t", term, contains)
			}
		}
	}
	login := func(email, next, target string) *http.Cookie {
		t.Helper()
		form := url.Values{"email": {email}, "next": {next}}
		request("/login", nil, form, http.StatusOK)
		u, err := url.Parse(mailLink)
		if err != nil || u.Query().Get("token") == "" || u.Query().Get("next") != next {
			t.Fatal("sign-in link did not carry the token and expected continuation")
		}
		if next != "" {
			checkBody(request(u.RequestURI(), nil, nil, http.StatusOK), true, `name="next" value="`+next+`"`)
		}
		w := request("/login/confirm", nil, url.Values{"token": {u.Query().Get("token")}, "next": {next}}, http.StatusSeeOther)
		redirect(w, target)
		return w.Result().Cookies()[0]
	}
	admin := login(adminMail, next, join)
	request(accountPath, admin, url.Values{"alias": {"Roster Owner"}, "about_me": {"Admin introduction"}}, http.StatusSeeOther)
	request(newCommunityPath, admin, url.Values{"name": {"Other Community"}, "about": {"A separate roster"}}, http.StatusSeeOther)
	redirect(request(join, nil, nil, http.StatusSeeOther), anchor)
	checkBody(request(path+"?view=published&lang=zh-CN", nil, nil, http.StatusOK), true,
		`href="`+roster+`">成员</a>`, `data-community-join="`+join+`"`, `sandbox="allow-scripts"`)
	public := request(roster, nil, nil, http.StatusOK)
	checkBody(public, true, loginPath(next), "Roster Owner", "Admin introduction", `class="index-role">Creator admin</span>`)
	checkBody(public, false, adminMail, `name="action"`)

	change := func(cookie *http.Cookie, action string, status int) *httptest.ResponseRecorder {
		return request(roster, cookie, url.Values{"action": {action}}, status)
	}
	request("/shared/forum/members", nil, nil, http.StatusNotFound)
	change(nil, "join", http.StatusUnauthorized)
	entry := withLoginNext(entryPath, next)
	member := login(otherMail, next, entry)
	change(member, "join", http.StatusForbidden)
	checkBody(request(entry, member, nil, http.StatusOK), true, `name="next" value="`+next+`"`)
	redirect(request(entryPath, member, url.Values{"alias": {"Roster Visitor"}, "intro": {"<b>Public intro</b>"}, "next": {next}}, http.StatusSeeOther), join)
	redirect(request(join, member, nil, http.StatusSeeOther), anchor)
	checkBody(request(roster, member, nil, http.StatusOK), true, `name="action" value="join"`)
	checkBody(request(roster, nil, nil, http.StatusOK), false, "Roster Visitor")
	rosterData("hacker-house", "Roster Visitor", false)

	foreign := httptest.NewRequest(http.MethodPost, origin+roster, strings.NewReader("action=join"))
	foreign.Header.Set("Origin", "https://preview.example")
	foreign.AddCookie(member)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, foreign)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign-origin join returned %d", w.Code)
	}
	for range 2 {
		redirect(change(member, "join", http.StatusSeeOther), anchor)
	}
	public = request(roster, nil, nil, http.StatusOK)
	checkBody(public, true, "Roster Visitor", "&lt;b&gt;Public intro&lt;/b&gt;")
	checkBody(public, false, otherMail, "<b>Public intro</b>")
	if strings.Count(public.Body.String(), "Roster Visitor") != 1 {
		t.Fatal("duplicate join added multiple entries")
	}
	checkBody(request("/shared/other-community/members", nil, nil, http.StatusOK), false, "Roster Visitor")
	rosterData("hacker-house", "Roster Visitor", true)
	rosterData("other-community", "Roster Visitor", false)
	request(path+"/about", member, url.Values{"about": {"Not an admin"}}, http.StatusForbidden)
	checkBody(request(roster, member, nil, http.StatusOK), true, `name="action" value="leave"`)
	for range 2 {
		redirect(change(member, "leave", http.StatusSeeOther), anchor)
	}
	redirect(change(admin, "leave", http.StatusSeeOther), anchor)
	public = request(roster, nil, nil, http.StatusOK)
	checkBody(public, false, "Roster Visitor")
	checkBody(public, true, "Roster Owner", `class="index-role">Creator admin</span>`)
	rosterData("hacker-house", "Roster Visitor", false)
	rosterData("hacker-house", "Roster Owner", true)
}

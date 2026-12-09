package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDirectoryEmailPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin = "https://cave.example"
	const rootEmail, viewerEmail, targetEmail = "root@cave.test", "viewer@cave.test", "target@cave.test"
	const checked = `name="share_email" value="yes" checked`
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	login := func(email string) (string, string) {
		t.Helper()
		token, hash, err := newToken()
		if err == nil {
			err = st.CreateLogin(ctx, email, []byte(email), now.Add(time.Minute))
		}
		if err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, []byte(email), hash, nil, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return token, u.ID
	}
	root, rootID := login(rootEmail)
	viewer, viewerID := login(viewerEmail)
	target, targetID := login(targetEmail)
	path := usersPath + "/" + targetID + "/email"
	viewerPath := usersPath + "/" + viewerID + "/email"
	h := New(st, Config{AppURL: origin, RequireApproval: true})
	request := func(method, path, site, cookie string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", site)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: status %d, want %d, cache %q", method, path, w.Code, status, w.Header().Get("Cache-Control"))
		}
		return w
	}
	get := func(path, cookie string) string {
		t.Helper()
		return request(http.MethodGet, path, "", cookie, nil, http.StatusOK).Body.String()
	}
	post := func(path, cookie string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		return request(http.MethodPost, path, origin, cookie, form, status)
	}
	requireReveal := func(cookie string) {
		t.Helper()
		w := post(path, cookie, nil, http.StatusOK)
		if w.Body.String() != targetEmail || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Fatal("did not get exactly the requested member’s address as plain text")
		}
	}
	if strings.Contains(get("/login", ""), `name="share_email"`) || !strings.Contains(get(entryPath, target), checked) {
		t.Fatal("expected a prechecked box on Enter, not on the sign-in screen")
	}
	fields := url.Values{"alias": {"Target"}, "intro": {"Fixture intro"}, "share_email": {"yes"}}
	post(entryPath, target, fields, http.StatusSeeOther)
	post(path, root, nil, http.StatusNotFound) // A pending applicant is not listed even when the box was checked.
	post(path, target, nil, http.StatusForbidden)
	if err := st.DecideEntry(ctx, rootID, targetID, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(get(accountPath, target), checked) {
		t.Fatal("approval did not preserve the signup preference")
	}
	const pathAttr = `data-email-path="`
	for _, cookie := range []string{"", root} {
		body := get(usersPath, cookie)
		if strings.Contains(body, targetEmail) || strings.Contains(body, rootEmail) || strings.Contains(body, pathAttr+path+`"`) != (cookie == root) {
			t.Fatal("directory leaked an email or showed the reveal control to the wrong viewer")
		}
	}

	h = New(st, Config{AppURL: origin}) // Check that auto-admission also honors an unchecked box.
	bad := post(entryPath, viewer, url.Values{"alias": {"Viewer"}, "intro": {""}}, http.StatusBadRequest)
	if body := bad.Body.String(); !strings.Contains(body, `name="share_email"`) || strings.Contains(body, checked) {
		t.Fatal("entry validation lost the unchecked choice")
	}
	post(entryPath, viewer, url.Values{"alias": {"Viewer"}, "intro": {"Fixture intro"}}, http.StatusSeeOther)
	if body := get(usersPath, root); !strings.Contains(body, `/members/`+viewerID) || strings.Contains(body, pathAttr+viewerPath) {
		t.Fatal("opted-out member should be listed without a reveal control")
	}
	post(viewerPath, target, nil, http.StatusNotFound)
	post(usersPath+"/"+rootID+"/email", viewer, nil, http.StatusNotFound) // Roots bypass signup; no sharing by default.
	if body := get("/members/"+targetID, viewer); strings.Contains(body, targetEmail) {
		t.Fatal("member profile leaked the sign-in email")
	}
	request(http.MethodGet, path, "", viewer, nil, http.StatusMethodNotAllowed)
	request(http.MethodPost, path, "https://preview.cave.example", viewer, nil, http.StatusForbidden)
	post(path, "", nil, http.StatusUnauthorized)
	requireReveal(viewer) // The viewer need not share their own address.

	settings := url.Values{"alias": {"Target"}, "about_me": {"Fixture intro"}}
	post(accountPath, target, settings, http.StatusSeeOther)
	post(path, viewer, nil, http.StatusNotFound) // Even if a tab still shows the old button.
	if strings.Contains(get(usersPath, viewer), pathAttr+path) || strings.Contains(get(accountPath, target), checked) {
		t.Fatal("revoking sharing did not clear the control and preference")
	}
	settings.Set("share_email", "yes")
	post(accountPath, target, settings, http.StatusSeeOther)
	requireReveal(viewer)
	if _, err := st.SetSuspended(ctx, rootID, targetID, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get(usersPath, viewer), pathAttr+path) {
		t.Fatal("directory offered to reveal a suspended member’s email")
	}
	post(path, viewer, nil, http.StatusNotFound)
	if _, err := st.SetSuspended(ctx, rootID, viewerID, true); err != nil {
		t.Fatal(err)
	}
	post(path, viewer, nil, http.StatusUnauthorized)
}

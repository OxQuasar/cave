package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDirectoryEmailPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin = "https://cave.example"
	const rootEmail, viewerEmail, targetEmail, pendingEmail = "root@cave.test", "viewer@cave.test", "target@cave.test", "pending@cave.test"
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	login := func(email string, admit bool) (string, string) {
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
		if admit {
			if err := st.SubmitEntry(ctx, u.ID, email[:strings.IndexByte(email, '@')], "Fixture intro", "en", false); err != nil {
				t.Fatal(err)
			}
		}
		return token, u.ID
	}
	_, rootID := login(rootEmail, false)
	viewer, viewerID := login(viewerEmail, true)
	_, targetID := login(targetEmail, true)
	pending, pendingID := login(pendingEmail, false)
	path := usersPath + "/" + targetID + "/email"
	h := New(st, Config{AppURL: origin})
	request := func(method, path, site, cookie string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, nil)
		r.Header.Set("Origin", site)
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
	for _, cookie := range []string{"", pending, viewer} {
		body := request(http.MethodGet, usersPath, "", cookie, http.StatusOK).Body.String()
		if strings.Contains(body, targetEmail) || strings.Contains(body, rootEmail) || strings.Contains(body, `data-email-path="`+path+`"`) != (cookie == viewer) {
			t.Fatal("directory leaked an email or showed the reveal control to the wrong viewer")
		}
	}
	if body := request(http.MethodGet, "/members/"+targetID, "", viewer, http.StatusOK).Body.String(); strings.Contains(body, targetEmail) {
		t.Fatal("member profile leaked the sign-in email")
	}
	request(http.MethodGet, path, "", viewer, http.StatusMethodNotAllowed)
	request(http.MethodPost, path, "https://preview.cave.example", viewer, http.StatusForbidden)
	request(http.MethodPost, path, origin, "", http.StatusUnauthorized)
	request(http.MethodPost, path, origin, pending, http.StatusForbidden)
	request(http.MethodPost, usersPath+"/"+pendingID+"/email", origin, viewer, http.StatusNotFound)
	w := request(http.MethodPost, path, origin, viewer, http.StatusOK)
	if w.Body.String() != targetEmail || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatal("did not get exactly the requested member’s address as plain text")
	}
	if _, err := st.SetSuspended(ctx, rootID, targetID, true); err != nil {
		t.Fatal(err)
	}
	if body := request(http.MethodGet, usersPath, "", viewer, http.StatusOK).Body.String(); strings.Contains(body, path) {
		t.Fatal("directory offered to reveal a suspended member’s email")
	}
	request(http.MethodPost, path, origin, viewer, http.StatusNotFound)
	if _, err := st.SetSuspended(ctx, rootID, viewerID, true); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, usersPath+"/"+rootID+"/email", origin, viewer, http.StatusUnauthorized)
}

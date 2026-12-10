package web

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestMemberPresencePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	const origin = "https://cave.example"
	const rootEmail = "operator@cave.test"
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	type browser struct {
		cookie string
		hash   []byte
		user   store.User
	}
	open := func(email string) browser {
		t.Helper()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return browser{token, hash, u}
	}
	root := open(rootEmail)
	member := open("builder@cave.test")
	if err := submitFixtureEntry(ctx, st, member.user.ID, "Builder", "Hello Cave", "en", store.EntryOptions{}); err != nil {
		t.Fatal(err)
	}
	otherDevice := open(member.user.Email)
	applicant := open("applicant@cave.test")
	h := New(st, Config{AppURL: origin})
	request := func(b browser, method, path, site, userID string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, nil)
		r.Header.Set("Origin", site)
		r.Header.Set("X-Cave-Presence-User", userID)
		if b.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: b.cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	ping := func(b browser) {
		t.Helper()
		request(b, http.MethodPost, "/api/presence", origin, b.user.ID, 204)
	}
	online := func(want int) {
		t.Helper()
		w := request(root, http.MethodGet, "/admin/online", "", "", 200)
		var result map[string]int
		err := json.Unmarshal(w.Body.Bytes(), &result)
		if err != nil || len(result) != 1 || result["count"] != want || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("expected private count %d, got %v (error: %v)", want, result, err)
		}
	}
	request(browser{}, http.MethodPost, "/api/presence", origin, root.user.ID, 401)
	request(applicant, http.MethodPost, "/api/presence", origin, applicant.user.ID, 403)
	request(member, http.MethodPost, "/api/presence", origin, root.user.ID, 401)
	request(member, http.MethodPost, "/api/presence", "https://preview.example", member.user.ID, 403)
	request(browser{}, http.MethodGet, "/admin/online", "", "", 303)
	request(member, http.MethodGet, "/admin/online", "", "", 403)
	online(0)
	ping(root)
	ping(member)
	ping(member)
	ping(otherDevice)
	online(2)
	body := request(root, http.MethodGet, "/admin", "", "", 200).Body.String()
	if !strings.Contains(body, `data-online-count>2</span>`) || !strings.Contains(body, `src="/static/presence.js"`) {
		t.Fatal("admin page is missing initial count or updates")
	}
	request(member, http.MethodPost, "/logout", origin, "", 303)
	online(2) // The other browser is still online.
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET last_visible_at = now() - interval '121 seconds' WHERE session_hash = $1`, otherDevice.hash); err != nil {
		t.Fatal(err)
	}
	online(1)
	ping(otherDevice)
	online(2)
	if _, err := st.SetSuspended(ctx, root.user.ID, member.user.ID, true); err != nil {
		t.Fatal(err)
	}
	online(1)
}

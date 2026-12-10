package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestNormalizeBookmarkURL(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"google.com", "https://google.com"},
		{"example.com/path?q=https://example.org", "https://example.com/path?q=https://example.org"},
		{"http://example.com:8080/path", "http://example.com:8080/path"},
		{"https://example.com", "https://example.com"},
		{"javascript:alert(1)", ""},
		{"mailto:hello@example.com", ""},
		{"ftp://example.com", ""},
		{"/example.com", ""},
		{"//example.com", ""},
		{"example.com@other.example", ""},
		{"example.com/a b", ""},
		{"example.com/" + strings.Repeat("x", 2030), ""},
	} {
		got, ok := normalizeBookmarkURL(tc.input)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("normalizeBookmarkURL(%q) = %q, %t; want %q", tc.input, got, ok, tc.want)
		}
	}
}

func TestBookmarksPrivacyPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	login := func(email string) (store.User, string) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateLogin(ctx, email, []byte(email), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, []byte(email), hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SubmitEntry(ctx, u.ID, "Member", "Hello Cave", "en", store.EntryOptions{}); err != nil {
			t.Fatal(err)
		}
		return u, cookie
	}
	owner, cookie := login("owner@example.test")
	_, other := login("other@example.test")
	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin})
	request := func(method, path, session string, form url.Values, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d\n%s", method, path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	profile := "/members/" + owner.ID
	const secret = "https://example.test/private-bookmark"
	form := url.Values{"url": {strings.TrimPrefix(secret, "https://")}}
	request("GET", personalLinksPath, "", nil, 303)
	request("POST", personalLinksPath, "", form, 401)
	request("POST", personalLinksPath, cookie, url.Values{"url": {"javascript:alert(1)"}}, 400)
	request("POST", personalLinksPath+"?public=yes", cookie, form, 303)
	if body := request("GET", personalLinksPath, cookie, nil, 200); !strings.Contains(body, secret) || !strings.Contains(body, "Private") {
		t.Fatal("owner should see the private bookmark entered without a title")
	}
	for _, viewer := range []string{"", other, cookie} {
		if body := request("GET", profile, viewer, nil, 200); strings.Contains(body, secret) || strings.Contains(body, `id="public-bookmarks"`) {
			t.Fatal("private bookmark leaked through the profile")
		}
	}
	if body := request("GET", personalLinksPath, other, nil, 200); strings.Contains(body, secret) {
		t.Fatal("private bookmark leaked through a different member's shelf")
	}
	rows, err := st.Bookmarks(ctx, owner.ID)
	if err != nil || len(rows) != 1 || rows[0].Public {
		t.Fatalf("should have one private bookmark: %+v, %v", rows, err)
	}
	edit := fmt.Sprintf("%s/%d", personalLinksPath, rows[0].ID)
	remove := url.Values{"action": {"remove"}}
	form.Set("title", "<b>A link</b>")
	form.Set("public", "yes")
	request("POST", edit, other, form, 404)
	request("POST", edit, other, remove, 404)
	request("POST", edit, cookie, form, 303)
	if body := request("GET", profile, "", nil, 200); !strings.Contains(body, secret) || !strings.Contains(body, `&lt;b&gt;A link&lt;/b&gt;`) || strings.Contains(body, `<b>A link</b>`) {
		t.Fatal("shared bookmark should render safely for signed-out visitors")
	}
	form.Del("public")
	request("POST", edit, cookie, form, 303)
	if body := request("GET", profile, "", nil, 200); strings.Contains(body, secret) {
		t.Fatal("unsharing did not hide the bookmark")
	}
	request("POST", edit, cookie, remove, 303)
	if body := request("GET", personalLinksPath, cookie, nil, 200); strings.Contains(body, secret) || !strings.Contains(body, "No bookmarks yet.") {
		t.Fatal("removed bookmark is still visible")
	}
}

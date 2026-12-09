package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestDirectMessagesPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	type member struct{ id, cookie string }
	login := func(email, alias string, approve bool) member {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		loginHash := []byte(email)
		if err := st.CreateLogin(ctx, email, loginHash, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, loginHash, hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SubmitEntry(ctx, u.ID, alias, "Fixture only", "en", store.EntryOptions{RequireApproval: !approve}); err != nil {
			t.Fatal(err)
		}
		return member{u.ID, cookie}
	}
	alice := login("alice-private@example.test", "Alice", true)
	bob := login("bob-private@example.test", "Bob", true)
	carol := login("carol-private@example.test", "Carol", true)
	pending := login("pending-private@example.test", "Bob Pending", false)
	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin})
	call := func(who member, method, path string, form url.Values, requestOrigin string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", requestOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if who.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: who.cookie})
			r.Header.Set("X-Cave-Message-User", who.id)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: got %d, want %d, headers %v\n%s", method, path, w.Code, want, w.Header(), w.Body.String())
		}
		return w.Body.String()
	}
	get := func(who member, path string, status int) string {
		return call(who, "GET", path, nil, origin, status)
	}
	post := func(who member, path string, form url.Values, status int) {
		call(who, "POST", path, form, origin, status)
	}
	bobPath, alicePath := directPath+"/"+bob.id, directPath+"/"+alice.id
	search := get(alice, directPath+"/search?q=bOB", 200)
	if !strings.Contains(search, bob.id) || strings.Contains(search, pending.id) || strings.Contains(search, "@") || get(alice, directPath+"/search?q=Alice", 200) != "[]\n" {
		t.Fatalf("alias search leaked or omitted a member: %s", search)
	}
	get(member{}, directPath, 401)
	get(pending, directPath+"/search?q=Bob", 403)
	get(member{id: alice.id, cookie: bob.cookie}, directPath, 401)
	const private = "Private DM <b>never AI context</b>"
	body := url.Values{"body": {private}}
	post(member{}, bobPath, body, 401)
	post(pending, bobPath, body, 403)
	post(alice, directPath+"/"+pending.id, body, 404)
	post(alice, alicePath, body, 404)
	post(alice, bobPath, url.Values{"body": {strings.Repeat("x", 2001)}}, 400)
	call(alice, "POST", bobPath, body, "null", 403)
	post(alice, bobPath, body, 204)
	if inbox := get(bob, directPath, 200); !strings.Contains(inbox, `"unread":1`) || !strings.Contains(inbox, alice.id) {
		t.Fatalf("missing unread badge: %s", inbox)
	}
	var thread struct{ Messages []store.DirectMessage }
	if err := json.Unmarshal([]byte(get(bob, alicePath, 200)), &thread); err != nil || len(thread.Messages) != 1 || thread.Messages[0].Body != private || !thread.Messages[0].Unread || thread.Messages[0].Mine {
		t.Fatalf("recipient did not get the private message: %+v, %v", thread, err)
	}
	read := url.Values{"id": {thread.Messages[0].ID}}
	post(alice, bobPath+"/read", read, 204) // Not the recipient: no effect.
	post(carol, alicePath+"/read", read, 204)
	if !strings.Contains(get(bob, directPath, 200), `"unread":1`) || strings.Contains(get(carol, alicePath, 200), "never AI context") || strings.Contains(get(carol, bobPath, 200), "never AI context") {
		t.Fatal("third party or sender could access or alter recipient's message")
	}
	post(bob, alicePath+"/read", read, 204)
	if !strings.Contains(get(bob, directPath, 200), `"unread":0`) {
		t.Fatal("recipient's read marker did not update the badge")
	}
	for range store.DirectMessageRate - 1 {
		post(alice, bobPath, body, 204)
	}
	post(alice, bobPath, body, 429)
	post(bob, alicePath, url.Values{"body": {"Reply"}}, 204)
	if !strings.Contains(get(bob, alicePath, 200), `"body":"Reply","mine":true`) {
		t.Fatal("recipient could not reply on the same conversation")
	}
	if !strings.Contains(get(alice, "/members/"+bob.id, 200), `/personal?message=`+bob.id) || strings.Contains(get(member{}, "/members/"+bob.id, 200), `/personal?message=`+bob.id) {
		t.Fatal("profile message link should appear only to signed-in members")
	}
}

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

// A community survives deletion when members step up, and is deleted when no
// one does. Every step reaches people through notifications.
func TestCommunityDeletionPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	if err := st.Seed(ctx, ""); err != nil {
		t.Fatal(err)
	}
	login := func(email string) (string, store.User) {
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
		if err == nil {
			err = st.SubmitEntry(ctx, u.ID, strings.Split(email, "@")[0], "Here to build", "en", store.EntryOptions{})
		}
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	alice, aliceUser := login("alice@example.test")
	bob, bobUser := login("bob@example.test")
	carol, carolUser := login("carol@example.test")
	const origin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, origin, previewOrigin, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, PreviewURL: previewOrigin, PreviewLink: pv.Link})
	request := func(cookie, method, path string, form url.Values, status int) string {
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
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}
	act := func(cookie, deletionID, action string, status int) {
		t.Helper()
		request(cookie, "POST", "/deletions/"+deletionID, url.Values{"action": {action}, "back": {"notifications"}}, status)
	}
	active := func(pageID string) store.Deletion {
		t.Helper()
		d, err := st.ActiveDeletion(ctx, pageID, "")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	admin := func(pageID string, u store.User) bool {
		t.Helper()
		ok, err := st.IsAdmin(ctx, pageID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	handover := func(u store.User) int64 {
		t.Helper()
		list, err := st.ReadNotifications(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range list {
			if n.Kind == store.NoticeDeletionHandover {
				return n.ID
			}
		}
		t.Fatal("no handover notification")
		return 0
	}
	afterWeek := time.Now().Add(store.DeletionWeek + time.Minute)

	request(alice, "POST", newCommunityPath, url.Values{"name": {"Rust Club"}, "about": {"Systems hacking."}}, 303)
	p, err := st.GetPageBySlug(ctx, "rust-club")
	if err != nil {
		t.Fatal(err)
	}
	propose := url.Values{"confirm": {"on"}}
	request(alice, "POST", "/shared/rust-club/deletion", nil, 400) // Must confirm.
	request(bob, "POST", "/shared/rust-club/deletion", propose, 403)
	request(alice, "POST", "/shared/forum/deletion", propose, 404)

	// A sole admin's proposal opens the member week at once and tells everyone.
	request(alice, "POST", "/shared/rust-club/deletion", propose, 303)
	request(alice, "POST", "/shared/rust-club/deletion", propose, 409)
	d := active(p.ID)
	if d.Status != "open" || d.ClosesAt.Before(time.Now().Add(store.DeletionWeek-time.Hour)) {
		t.Fatalf("sole admin deletion = %+v", d)
	}
	if !strings.Contains(request(bob, "GET", "/personal/settings", nil, 200), `Notifications (1)`) {
		t.Fatal("members should see one unread notification")
	}
	if body := request(bob, "GET", notificationsPath, nil, 200); !strings.Contains(body, `value="step-up"`) || !strings.Contains(body, `class="notification unread"`) {
		t.Fatal("the deletion notice should offer to step up")
	}
	if strings.Contains(request(bob, "GET", "/personal/settings", nil, 200), `Notifications (`) {
		t.Fatal("opening notifications should mark them read")
	}
	if !strings.Contains(request("", "GET", "/shared/rust-club", nil, 200), `id="deletion"`) {
		t.Fatal("the community page should announce the deletion")
	}
	act(bob, d.ID, "step-up", 303)
	act(carol, d.ID, "step-up", 303)
	act(alice, d.ID, "step-up", 403) // Admins cannot step up.
	act(alice, d.ID, "agree", 409)   // The vote is over.

	// At the deadline, everyone who stepped up becomes an admin.
	if n, err := st.SettleDeletions(ctx, time.Now()); err != nil || n != 0 {
		t.Fatalf("settled before the deadline: %d, %v", n, err)
	}
	if n, err := st.SettleDeletions(ctx, afterWeek); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v", n, err)
	}
	if !admin(p.ID, bobUser) || !admin(p.ID, carolUser) || !admin(p.ID, aliceUser) {
		t.Fatal("volunteers should join the earlier admin")
	}
	act(bob, d.ID, "withdraw", 409)
	if body := request(alice, "GET", notificationsPath, nil, 200); !strings.Contains(body, `value="leave"`) {
		t.Fatal("the earlier admin should be asked whether to stay on")
	}
	n := handover(aliceUser)
	request(alice, "POST", notificationsPath+"/1x", url.Values{"action": {"leave"}}, 400)
	request(bob, "POST", notificationsPath+"/"+strconv.FormatInt(n, 10), url.Values{"action": {"leave"}}, 404) // Not Bob's.
	request(alice, "POST", notificationsPath+"/"+strconv.FormatInt(n, 10), url.Values{"action": {"leave"}}, 303)
	request(alice, "POST", notificationsPath+"/"+strconv.FormatInt(n, 10), url.Values{"action": {"stay"}}, 409)
	if admin(p.ID, aliceUser) {
		t.Fatal("stepping down should remove the admin")
	}

	// With two admins, either can reject; both must agree.
	request(bob, "POST", "/shared/rust-club/deletion", propose, 303)
	d = active(p.ID)
	if d.Status != "voting" {
		t.Fatalf("two-admin deletion = %+v", d)
	}
	if body := request(carol, "GET", notificationsPath, nil, 200); !strings.Contains(body, `value="agree"`) || !strings.Contains(body, `value="reject"`) {
		t.Fatal("the other admin should vote from the notification")
	}
	act(alice, d.ID, "reject", 403) // No longer an admin.
	act(carol, d.ID, "reject", 303)
	if body := request(bob, "GET", notificationsPath, nil, 200); !strings.Contains(body, "rejected deleting") {
		t.Fatal("the proposer should hear about the rejection")
	}
	request(bob, "POST", "/shared/rust-club/deletion", propose, 303)
	d = active(p.ID)
	act(carol, d.ID, "agree", 303)
	if d = active(p.ID); d.Status != "open" {
		t.Fatalf("agreed deletion = %+v", d)
	}
	if !strings.Contains(request(alice, "GET", notificationsPath, nil, 200), `value="step-up"`) {
		t.Fatal("a former admin can step up like any member")
	}

	// No one steps up: the community is deleted everywhere, and its name is free.
	if n, err := st.SettleDeletions(ctx, afterWeek); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v", n, err)
	}
	request(alice, "GET", "/shared/rust-club", nil, 404)
	request("", "GET", reviewPath(p.ID), nil, 404)
	request(bob, "GET", "/pages/"+p.ID+"/editor", nil, 404)
	if strings.Contains(request("", "GET", "/directory", nil, 200), "Rust Club") {
		t.Fatal("a deleted community should leave Communities")
	}
	r := httptest.NewRequest("GET", "/live/rust-club/", nil)
	r.Host = "preview.example"
	w := httptest.NewRecorder()
	if pv.ServeHTTP(w, r); w.Code != http.StatusNotFound {
		t.Fatalf("deleted live page: HTTP %d", w.Code)
	}
	if body := request(bob, "GET", notificationsPath, nil, 200); !strings.Contains(body, "was deleted") {
		t.Fatal("admins should hear that the community was deleted")
	}
	if err := st.Seed(ctx, ""); err != nil {
		t.Fatal(err)
	}
	request(alice, "POST", newCommunityPath, url.Values{"name": {"Rust Club"}, "about": {"Again."}}, 303)
}

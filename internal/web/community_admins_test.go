package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestCommunityAdminChangesPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin, path = "https://cave.example", "/shared/role-test"
	h := New(st, Config{AppURL: origin})
	type account struct{ id, token string }
	member := func(alias string) account {
		t.Helper()
		email := alias + "@cave.test"
		login := []byte(email)
		now := time.Now().UTC()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreateLogin(ctx, email, login, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, login, hash, nil, now, now.Add(time.Minute))
		if err == nil {
			err = st.SubmitEntry(ctx, u.ID, alias, "Hello", "en", store.EntryOptions{})
		}
		if err != nil {
			t.Fatal(err)
		}
		return account{u.ID, token}
	}
	founder, alice, bob := member("Founder"), member("Alice"), member("Bob")
	request := func(u account, route string, form url.Values, status int) string {
		t.Helper()
		method := http.MethodGet
		if form != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, origin+route, strings.NewReader(form.Encode()))
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: u.token})
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d, want %d: %s", method, route, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}
	change := func(actor, target account, action string, status int) {
		t.Helper()
		request(actor, path+"/admins/"+target.id, url.Values{"action": {action}}, status)
	}
	request(founder, newCommunityPath, url.Values{"name": {"Role Test"}, "about": {"Testing roles"}}, 303)
	p, err := st.GetPageBySlug(ctx, "role-test")
	if err != nil || p.CreatorID != founder.id {
		t.Fatalf("creator not recorded: %s, %v", p.CreatorID, err)
	}
	isAdmin := func(u account) bool {
		t.Helper()
		admin, err := st.IsAdmin(ctx, p.ID, u.id)
		if err != nil {
			t.Fatal(err)
		}
		return admin
	}
	join := url.Values{"action": {"join"}}
	change(founder, alice, "grant", 409) // Approved on Cave, but not in this community.
	request(alice, path+"/members", join, 303)
	request(bob, path+"/members", join, 303)
	change(alice, bob, "grant", 403)
	if page := request(founder, path+"/members", nil, 200); !strings.Contains(page, `value="grant"`) || !strings.Contains(page, "Creator admin") {
		t.Fatal("founder should see promotion controls and the creator badge")
	}
	change(founder, alice, "grant", 303)
	change(alice, bob, "grant", 303) // A delegated admin can delegate too.
	change(alice, founder, "remove", 403)
	change(alice, alice, "remove", 403)
	if page := request(alice, path+"?panel=admin", nil, 200); !strings.Contains(page, `aria-label="Remove Bob as admin"`) || strings.Contains(page, `aria-label="Remove Founder as admin"`) {
		t.Fatal("Admin panel should show removal only for removable admins")
	}
	change(alice, bob, "remove", 303)
	change(bob, alice, "remove", 403)
	request(bob, path+"/about", url.Values{"about": {"Denied after demotion"}}, 403)
	if page := request(bob, path+"/members", nil, 200); !strings.Contains(page, `value="leave"`) || strings.Contains(page, `value="grant"`) {
		t.Fatal("demotion should leave the former admin on the roster without admin controls")
	}
	request(founder, path+"/deletion", url.Values{"confirm": {"on"}}, 303)
	change(founder, alice, "remove", 409) // Cannot remove the other voter to force agreement.
	change(alice, bob, "grant", 409)
	d, err := st.ActiveDeletion(ctx, p.ID, founder.id)
	if err != nil || d.Status != "voting" || d.Agreed != 1 || d.Admins != 2 || !isAdmin(founder) || !isAdmin(alice) || isAdmin(bob) {
		t.Fatalf("role changes affected the deletion vote: %+v, %v", d, err)
	}
	request(alice, "/deletions/"+d.ID, url.Values{"action": {"agree"}}, 303)
	change(alice, bob, "grant", 409) // Still locked during the rescue week.
}

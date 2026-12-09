package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestRootMemberControlsPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const rootEmail, memberEmail, otherEmail = "root@cave.test", "member@cave.test", "other@cave.test"
	const origin = "https://cave.example"
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	var sent int
	h := New(st, Config{AppURL: origin, Mailer: func(_, _, _ string) error { sent++; return nil }})
	request := func(cookie, path string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodGet
		if form != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %.400s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	now := time.Now().UTC()
	signIn := func(email string, link []byte) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err == nil {
			err = st.CreateLogin(ctx, email, link, now.Add(time.Minute))
		}
		if err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, link, hash, nil, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	allow := func(userID string, want bool) {
		t.Helper()
		got, err := st.SharedAllowance(ctx, userID)
		if err != nil || got.Allowed != want || got.Cap != 500000 {
			t.Fatalf("shared allowance: %+v, %v; want allowed=%v and default cap", got, err, want)
		}
	}
	root, rootUser := signIn(rootEmail, []byte("root login"))
	request(root, adminPath+"/shared-cap", url.Values{"cap": {"500000"}}, 303)
	if body := request(root, adminPath, nil, 200).Body.String(); !strings.Contains(body, `name="enabled" value="yes" checked`) || strings.Contains(body, `/admin/members/`+rootUser.ID) {
		t.Fatal("the checkbox should ship checked and root accounts should have no suspend control")
	}
	cookie, member := signIn(memberEmail, []byte("member login"))
	allow(member.ID, false) // Email verification is not admission.
	if err := st.SubmitEntry(ctx, member.ID, "Fixture member", "Hi", "en", store.EntryOptions{RequireApproval: true}); err != nil {
		t.Fatal(err)
	}
	allow(member.ID, false)
	if err := st.DecideEntry(ctx, rootUser.ID, member.ID, true); err != nil {
		t.Fatal(err)
	}
	allow(member.ID, true)
	request(cookie, adminPath+"/shared-auto-grant", url.Values{}, 403)
	request(root, adminPath+"/shared-auto-grant", url.Values{}, 303)
	allow(member.ID, true)
	_, other := signIn(otherEmail, []byte("other login"))
	if err := st.SubmitEntry(ctx, other.ID, "Later member", "Hi", "en", store.EntryOptions{}); err != nil {
		t.Fatal(err)
	}
	allow(other.ID, false)
	request(root, adminPath+"/shared-auto-grant", url.Values{"enabled": {"yes"}}, 303)
	allow(other.ID, false) // Re-enabling is not retroactive.

	p, err := st.PersonalPage(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	pair, agent := []byte("pair"), []byte("agent bearer")
	if err := st.PairAgent(ctx, p.ID, member.ID, pair); err != nil {
		t.Fatal(err)
	}
	if err := st.ExchangeAgent(ctx, pair, agent); err != nil {
		t.Fatal(err)
	}
	oldLink := []byte("outstanding login link")
	if err := st.CreateLogin(ctx, memberEmail, oldLink, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	route := adminPath + "/members/" + member.ID
	suspend := url.Values{"action": {"suspend"}}
	request(cookie, route, suspend, 403)
	request(root, adminPath+"/members/"+rootUser.ID, suspend, 403)
	request(root, route, suspend, 303)
	if body := request(root, adminPath, nil, 200).Body.String(); !strings.Contains(body, `value="unsuspend"`) {
		t.Fatal("admin cannot see an unsuspend action")
	}
	if w := request(cookie, personalPath, nil, 303); w.Header().Get("Location") != "/login" {
		t.Fatal("suspension did not revoke the browser session")
	}
	request("", "/login", url.Values{"email": {memberEmail}}, 200)
	if sent != 0 {
		t.Fatal("mailed a new login link to a suspended account")
	}
	allow(member.ID, false)
	if err := st.CheckAgent(ctx, agent); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("agent accepted after suspension: %v", err)
	}
	if err := st.PairAgent(ctx, p.ID, member.ID, pair); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("pairing accepted after suspension: %v", err)
	}
	request(root, route, url.Values{"action": {"unsuspend"}}, 303)
	request(cookie, personalPath, nil, 303) // The old browser cookie stays dead.
	if _, err := st.ConsumeLogin(ctx, oldLink, []byte("new session"), nil, now, now.Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old magic link revived: %v", err)
	}
	if err := st.CheckAgent(ctx, agent); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("old paired agent revived: %v", err)
	}
	allow(member.ID, true) // Original grant and data were preserved.
	request(root, adminPath+"/shared/"+member.ID, url.Values{"action": {"revoke"}}, 303)
	newCookie, _ := signIn(memberEmail, []byte("fresh login"))
	request(newCookie, personalPath, nil, 200)
	allow(member.ID, false) // Sign-in must not silently re-grant access.
	request(root, route, suspend, 303)
	if err := st.SetRootAdmins(ctx, []string{memberEmail}); err != nil {
		t.Fatal(err)
	}
	newRoot, verified := signIn(memberEmail, []byte("new root login"))
	if !verified.RootAdmin {
		t.Fatal("server configuration did not recover the suspended member as root")
	}
	request(newRoot, adminPath, nil, 200)
}

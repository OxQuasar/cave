package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/store"
)

func TestSharedAIPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const rootEmail = "root@example.test"
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	login := func(email string, join bool) (string, store.User) {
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
		if err == nil && join {
			err = st.SubmitEntry(ctx, u.ID, "Member", "Builds pages", "en", false)
		}
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	root, _ := login(rootEmail, false)
	member, memberUser := login("member@example.test", true)
	page, err := st.PersonalPage(ctx, memberUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, page.ID, memberUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	sharedCalls := 0
	shared := &SharedAI{Name: "DeepSeek", Model: "fixture-model", Provider: turnFunc(func(ctx context.Context, req ai.Request) (ai.Turn, error) {
		sharedCalls++
		return ai.Fake{}.Turn(ctx, req)
	})}
	svc := chatrun.Service{Store: st}
	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin, Chat: svc.ServeRun, DefaultAIProfile: "off", Shared: shared})
	request := func(cookie, method, path, contentType, body, selection string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", contentType)
		r.Header.Set("X-Cave-AI-Selection", selection)
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	get := func(cookie, path string, status int) string {
		return request(cookie, "GET", path, "", "", "", status).Body.String()
	}
	setAccess := func(cookie, action string, status int) {
		request(cookie, "POST", adminPath+"/shared/"+memberUser.ID, "application/x-www-form-urlencoded", url.Values{"action": {action}}.Encode(), "", status)
	}
	run := func(selection string, status int) string {
		return request(member, "POST", threadPath(thread.ID)+"/run", "application/json", `{"prompt":"Add a shared account test"}`, selection, status).Body.String()
	}

	if !strings.Contains(get(root, personalPath, 200), `href="/admin"`) || strings.Contains(get(member, personalPath, 200), `href="/admin"`) {
		t.Fatal("the Root admin link should appear on My Home for root admins only")
	}
	get(member, adminPath, 403)
	setAccess(member, "grant", 403)
	run(defaultChatProvider, 412) // No credential and no grant.

	setAccess(root, "grant", 303)
	home := get(member, personalPath, 200)
	if !strings.Contains(home, `data-ai-selection="shared"`) || !strings.Contains(home, "Cave shared account (DeepSeek)") {
		t.Fatal("a granted member's chat does not select the shared account")
	}
	if body := run("shared", 200); !strings.Contains(body, "event: usage") || !strings.Contains(body, "event: done") || sharedCalls == 0 {
		t.Fatalf("shared run did not finish with usage (calls %d): %s", sharedCalls, body)
	}
	admin := get(root, adminPath, 200)
	members, err := st.MemberUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var row store.MemberUsage
	for _, m := range members {
		if m.ID == memberUser.ID {
			row = m
		}
	}
	if !row.SharedAI || row.SharedInput == 0 || row.SharedInput != row.Input || !strings.Contains(admin, `id="member-`+memberUser.ID+`"`) ||
		!strings.Contains(admin, tokens(row.SharedInput)+" / "+tokens(row.SharedOutput)) || !strings.Contains(admin, `value="revoke"`) {
		t.Fatalf("root admin page does not show the member's shared usage: %+v", row)
	}

	setAccess(root, "revoke", 303)
	calls := sharedCalls
	if body := run("shared", 412); !strings.Contains(body, "No AI credential is connected") || sharedCalls != calls {
		t.Fatal("a revoked member could still run on the shared account")
	}
}

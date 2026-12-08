package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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
	sharedCalls, sharedModel := 0, ""
	shared := &SharedAI{Name: "DeepSeek", Models: []ai.Model{{ID: "fixture-pro"}, {ID: "fixture-flash"}}, Provider: func(m ai.Model) ai.Provider {
		return turnFunc(func(ctx context.Context, req ai.Request) (ai.Turn, error) {
			sharedCalls++
			sharedModel = m.ID
			return ai.Fake{}.Turn(ctx, req)
		})
	}}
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
	if body := run("shared", 200); !strings.Contains(body, "event: usage") || !strings.Contains(body, "event: done") || sharedCalls == 0 || sharedModel != "fixture-pro" {
		t.Fatalf("shared run did not finish with usage on the default model (calls %d, model %q): %s", sharedCalls, sharedModel, body)
	}
	// Only root admins switch the shared model; members see it but can't change it.
	request(member, "POST", adminPath+"/shared-model", "application/x-www-form-urlencoded", "model=fixture-flash", "", 403)
	request(root, "POST", adminPath+"/shared-model", "application/x-www-form-urlencoded", "model=not-listed", "", 400)
	request(root, "POST", adminPath+"/shared-model", "application/x-www-form-urlencoded", "model=fixture-flash", "", 303)
	if body := get(root, adminPath, 200); !strings.Contains(body, `<option value="fixture-flash" selected>`) {
		t.Fatal("root admin page does not show the chosen shared model")
	}
	if settings := get(member, aiSettings, 200); !strings.Contains(settings, "<code>fixture-flash</code> · chosen by a root admin") || strings.Contains(settings, `name="model"`) {
		t.Fatal("a member should see the shared model without a switch")
	}
	request(member, "POST", personalPath+"/ai-model", "application/x-www-form-urlencoded", "model=fixture-pro", "", 400)
	run("shared", 200)
	if sharedModel != "fixture-flash" {
		t.Fatalf("shared run used %q after the root admin switched models", sharedModel)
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
	calls := sharedCalls
	if !row.SharedAI || row.SharedInput == 0 || row.SharedInput != row.Input || !strings.Contains(admin, `id="member-`+memberUser.ID+`"`) ||
		!strings.Contains(admin, tokens(row.SharedInput)+" / "+tokens(row.SharedOutput)) || !strings.Contains(admin, `value="revoke"`) {
		t.Fatalf("root admin page does not show the member's shared usage: %+v", row)
	}

	// Monthly caps: a member's own cap overrides the default; both block before a call.
	setCap := func(path, cap string, status int) {
		t.Helper()
		form := url.Values{"cap": {cap}}
		if path != adminPath+"/shared-cap" {
			form.Set("action", "cap")
		}
		request(root, "POST", path, "application/x-www-form-urlencoded", form.Encode(), "", status)
	}
	memberCap := adminPath + "/shared/" + memberUser.ID
	const capMessage = "You’ve used this month’s shared account tokens"
	setCap(memberCap, "lots", 400)
	setCap(memberCap, "1", 303)
	calls = sharedCalls
	if body := run("shared", 412); !strings.Contains(body, capMessage) || sharedCalls != calls {
		t.Fatal("a member over their cap could still start a shared run")
	}
	if settings := get(member, aiSettings, 200); !strings.Contains(settings, "cap reached") {
		t.Fatal("AI settings do not tell the member the cap is reached")
	}
	if admin := get(root, adminPath, 200); !strings.Contains(admin, `<td class="warning">`) || !strings.Contains(admin, `name="cap" value="1"`) {
		t.Fatal("root admin page does not flag the capped member")
	}
	setCap(memberCap, "", 303) // Back to the default: none yet.
	run("shared", 200)
	setCap(adminPath+"/shared-cap", "1", 303)
	run("shared", 412)
	setCap(memberCap, "10M", 303) // A member's own cap overrides the default.
	run("shared", 200)
	// A cap reached during a run stops its next model call.
	allowance, err := st.SharedAllowance(ctx, memberUser.ID)
	if err != nil || allowance.Cap != 10_000_000 {
		t.Fatalf("allowance %+v, %v", allowance, err)
	}
	setCap(memberCap, strconv.FormatInt(allowance.Used+1, 10), 303)
	calls = sharedCalls
	if body := run("shared", 200); !strings.Contains(body, capMessage) || !strings.Contains(body, "event: error") || sharedCalls != calls+1 {
		t.Fatalf("a cap reached mid-run did not stop the next call (calls %d): %s", sharedCalls-calls, body)
	}

	setAccess(root, "revoke", 303)
	calls = sharedCalls
	if body := run("shared", 412); !strings.Contains(body, "No AI credential is connected") || sharedCalls != calls {
		t.Fatal("a revoked member could still run on the shared account")
	}
}

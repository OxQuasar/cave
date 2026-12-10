package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

func TestPostRequiresExactOrigin(t *testing.T) {
	const origin = "https://cave.example"
	h := New(nil, Config{AppURL: "https://Cave.Example:443/", PreviewURL: "https://preview.example"})
	// Rejections must happen before any session/store access, including on public
	// auth endpoints and POST requests to routes not yet registered.
	token, _, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/login", "/login/confirm", "/logout", openAIKeyPath, openAIKeyPath + "/remove", "/threads/id/run", "/api/pages/page/posts/projects/commit", "/pages/id/draft/submit", "/pages/id/proposals/id", "/unknown"} {
		for _, origins := range [][]string{nil, {"null"}, {"https://preview.example"}, {"http://cave.example"}, {origin + ":444"}, {origin + ".evil.example"}, {origin + "/"}, {origin + ", " + origin}, {origin, origin}} {
			r := httptest.NewRequest(http.MethodPost, origin+path, nil)
			r.Header["Origin"] = origins
			r.Header.Set("Referer", origin+"/") // A forged or omitted Origin never falls back to Referer.
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: token})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("POST %s Origin=%q => %d, headers %v", path, origins, w.Code, w.Header())
			}
		}
	}
	r := httptest.NewRequest(http.MethodPost, origin+"/threads/id/run", strings.NewReader(`{"prompt":"hi"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("same-origin unsigned chat => %d, want 401", w.Code)
	}
}

func TestMagicLinkGETIsConfirmationOnly(t *testing.T) {
	token, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != sha256.Size || !bytes.Equal(hash, tokenHash(token)) || bytes.Equal(hash, []byte(token)) {
		t.Fatal("token did not round-trip to a distinct SHA-256 digest")
	}
	if tokenHash(token+"=") != nil || tokenHash(strings.Repeat("*", len(token))) != nil {
		t.Fatal("accepted a malformed token")
	}
	const email = "participant@example.com"
	linkToken := token + "." + tokenEncoding.EncodeToString([]byte(email))
	seen, digest := loginTokenHash(linkToken)
	_, modified := loginTokenHash(token + "." + tokenEncoding.EncodeToString([]byte("other@example.com")))
	if seen != email || len(digest) != sha256.Size || len(modified) != sha256.Size || bytes.Equal(digest, modified) {
		t.Fatal("the confirmation address must be bound to the token hash")
	}
	h := New(nil, Config{AppURL: "http://localhost:8080"})
	for range 2 { // Neither a scanner nor a recipient GET can call the store.
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login/confirm?token="+linkToken+"&next=//elsewhere.example", nil))
		if w.Code != http.StatusOK || len(w.Result().Cookies()) > 0 || w.Header().Get("Location") != "" {
			t.Fatalf("confirmation GET: %d %v", w.Code, w.Header())
		}
		body := w.Body.String()
		if !strings.Contains(body, `method="post" action="/login/confirm"`) || !strings.Contains(body, `name="token" value="`+linkToken+`"`) || !strings.Contains(body, email) {
			t.Fatalf("confirmation does not show the address and explicitly POST the token: %s", w.Body)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/login/confirm?token="+linkToken, nil)
	r.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("query token must not be consumed by POST: %d", w.Code)
	}
}

func TestSessionCookiesAndPreviewIsolation(t *testing.T) {
	for _, env := range []struct {
		app, preview, name string
		secure             bool
	}{
		{"http://localhost:8080", "http://127.0.0.1:8081", "cave_session", false},
		{"https://cave.example", "https://preview.example", "__Host-cave_session", true},
	} {
		a := &app{config: Config{AppURL: env.app, PreviewURL: env.preview}}
		if err := a.configure(); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		c := a.sessionCookie("opaque", now)
		if c.Name != env.name || c.Secure != env.secure || c.Domain != "" || c.Path != "/" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || !c.Expires.Equal(now.Add(sessionTTL)) {
			t.Fatalf("wrong cookie for %s: %+v", env.app, c)
		}
		if c := a.sessionCookie("", now); c.MaxAge != -1 || c.Name != env.name || c.Domain != "" || c.Secure != env.secure {
			t.Fatalf("wrong expiry cookie: %+v", c)
		}
		for _, raw := range []string{env.app + "/grant", "//preview.example/grant", "javascript:alert(1)", env.preview + ".evil.example/grant"} {
			a.config.PreviewLink = func(string, string) string { return raw }
			if got := a.revisionURL("page", "revision"); got != "" {
				t.Fatalf("unsafe preview URL: %q", got)
			}
		}
		a.config.PreviewLink = func(page, revision string) string { return env.preview + "/grant/" + page + "/" + revision }
		if got, want := a.revisionURL("page", "revision"), env.preview+"/grant/page/revision"; got != want {
			t.Fatalf("revision preview = %q, want %q", got, want)
		}
	}
	for _, c := range []Config{
		{AppURL: "http://public.example"}, {AppURL: "https://cave.example/elsewhere"},
		{AppURL: "https://cave.example", PreviewURL: "https://cave.example:8443"},
		{AppURL: "https://cave.example", PreviewURL: "https://cave.example.:8443"},
		{AppURL: "https://cave.example", PreviewURL: "http://127.0.0.1:8081"},
		{AppURL: "http://127.0.0.1:8080", PreviewURL: "http://127.1:8081"},
	} {
		if err := (&app{config: c}).configure(); err == nil {
			t.Fatalf("accepted unsafe configuration: %+v", c)
		}
	}
}

func TestTrustedShellTemplates(t *testing.T) {
	user := store.User{ID: "user", Approved: true}
	page := store.Page{ID: "page", Slug: "hacker-house", Title: "Hacker House", Kind: "shared"}
	forum := store.Page{ID: "forum", Slug: "forum", Title: "Forum", Kind: "shared"}
	tests := []struct {
		name string
		v    view
		want []string
	}{
		{"home", view{Title: "Cave", Screen: "home"}, []string{`<html lang="en" class="manual-page">`, `CAVE(1)`, `<h1 id="entry-title">Let&#39;s Build.</h1>`, `Build your home page on Cave.`, `Whatever we want. Let&#39;s go.`, `class="landing-action" href="/login">Sign in</a>`, `href="/directory"`, `href="/users"`}},
		{"home", view{Title: "Cave", Screen: "home", Lang: chinese}, []string{`<html lang="zh-CN" class="manual-page">`, `CAVE(1)`, `<h1 id="entry-title">同劳同乐</h1>`, `在 Cave 搭建你的主页。`, `class="landing-action" href="/login">登录</a>`}},
		{"home", view{Title: "Cave", Screen: "home", User: user}, []string{`CAVE(1)`, `class="landing-action" href="/personal">Open my homepage</a>`}},
		{"directory", view{Title: "Communities", Screen: "directory", Data: []communityLink{{Title: "Hacker House", Path: "/shared/hacker-house", About: "Build together."}}}, []string{`<html lang="en" class="manual-page">`, `CAVE(1)`, `href="/static/entry.css"`, `class="nav-section" href="/directory" aria-current="page">Communities</a>`, `class="nav-section" href="/about">About Cave</a>`, `href="/personal">My Home</a>`, `<span lang="zh-CN">社区</span>`, `<span lang="en">Communities</span>`, `href="/shared/hacker-house">Hacker House</a>`}},
		{"about", view{}, []string{
			`CAVE(1)`, `Support and abuse reports`, `href="/members/3e8e9750-abbf-4910-be02-0c5f5ffb3ff3">Kai</a>`, `approved Cave account to send a message`,
			`Your personal page is your home to build what you like with AI.`, `<strong>Edit draft</strong>`, `<strong>Use Cave’s AI Chat.</strong>`, `href="/personal/ai-settings#credentials-heading">AI settings</a>`,
			`href="/personal/ai-settings#local-agent-heading">AI settings → Pair an external agent</a>`, `<strong>Authorize and copy</strong>`,
			`<strong>Save privately</strong>`, `<strong>Publish this version</strong>`, `to save and publish the version you’re previewing.`, `Neither AI option publishes for you.`,
			`<strong>Cancel changes</strong>`, `click again to return to the published version`,
			`<strong>Members → Join community</strong>`, `href="/directory/new">My Home → Create community</a>`,
			`<h3>Proposing changes to community pages:</h3>`, `<strong>Submit for review</strong>`, `<strong>Approve and publish</strong>`,
		}},
		{"about", view{Lang: chinese, User: user}, []string{
			`CAVE(1)`, `支持与滥用举报`, `请在 Cave 私信`, `href="/members/3e8e9750-abbf-4910-be02-0c5f5ffb3ff3">Kai</a>`,
			`<strong>编辑草稿</strong>`, `<strong>使用 Cave 的 AI 对话。</strong>`, `<strong>授权并复制说明</strong>`, `<strong>私下保存</strong>`, `<strong>发布此版本</strong>`,
			`<strong>取消修改</strong>`, `再点一次可恢复到已发布的版本`,
			`<h3>如何为社区页面提出修改：</h3>`, `<strong>提交审核</strong>`, `<strong>批准并发布</strong>`,
		}},
		{"newCommunity", view{User: user, Data: communityForm{Name: `<img src=x onerror=alert(1)>`}}, []string{`CAVE(1)`, `href="/static/entry.css"`, `method="post" action="/directory/new"`, `name="about"`, `value="&lt;img`}},
		{"login", view{Screen: "login", Next: "agent"}, []string{`CAVE(1)`, `href="/static/entry.css"`, `method="post" action="/login"`, `name="next" value="agent"`, `type="email" name="email"`}},
		{"loginSent", view{Screen: "loginSent", Lang: chinese, Data: emailLinkFlow{path: signupPath}}, []string{`CAVE(1)`, `查看收件箱`, `class="entry-followup" href="/signup"`}},
		{"confirmLogin", view{Screen: "confirmLogin", Data: loginConfirmation{}}, []string{`CAVE(1)`, `method="post" action="/login/confirm"`, `type="hidden" name="token"`}},
		{"problem", view{Title: "Not Found"}, []string{`CAVE(1)`, `href="/static/entry.css"`, `Not Found`}},
		{"agentGuide", view{Title: "Agent API guide"}, []string{`CAVE(1)`, `href="/static/entry.css"`, `Connect your agent`}},
		{"forum", view{Data: forumView{Page: forum}}, []string{`CAVE(1)`, `href="/static/forum.css"`, `href="/forum/discussions"`}},
		{"forumThread", view{Data: forumView{Post: store.ForumPost{Title: "Discussion"}}}, []string{`CAVE(1)`, `href="/static/forum.css"`, `<h1>Discussion</h1>`}},
		{"board", view{Data: boardView{Page: page, Path: "/shared/hacker-house", LiveURL: "http://127.0.0.1:8081/live/hacker-house/"}}, []string{`CAVE(1)`, `src="http://127.0.0.1:8081/live/hacker-house/#cave-storage=`, `sandbox="allow-scripts"`}},
		{"personal", view{User: user, PersonalTab: "page", Data: personalView{Previewing: true, editorView: editorView{Page: store.Page{ID: "mine", Kind: "personal"}, Surface: homeEditor, Active: store.Thread{ID: "thread"}, PreviewSite: "https://preview.example", PreviewURL: "https://preview.example/grant"}}}, []string{`CAVE(1)`, `class="personal-main"`, `<details class="chat-dock" data-home-chat open>`, `class="chat-working" x-cloak x-show="busy" aria-hidden="true"`, `action="/threads/thread/run"`, `action="/pages/mine/draft/apply?from=home"`, `href="/personal/links"`, `href="/personal/ai-settings"`, `sandbox="allow-scripts"`}},
		{"personalLinks", view{Screen: "personalLinks", User: user, PersonalTab: "links", Data: linksView{Bookmarks: []store.Bookmark{{ID: 1, Title: "Hacker House", URL: "https://cave.example/shared/hacker-house"}}}}, []string{`CAVE(1)`, `href="/personal/links" aria-current="page"`, `href="https://cave.example/shared/hacker-house"`, `action="/personal/links/1"`, `<input type="text" name="url" inputmode="url"`, `href="/directory">Browse Communities</a> · <a href="/members/user">My page</a> · <a href="/users">Users</a>`}},
		{"personalSettings", view{User: user, PersonalTab: "settings", Data: settingsView{aiStatus: aiStatus{AIProfile: "off"}}}, []string{`CAVE(1)`, `href="/personal/ai-settings" aria-current="page"`, `name="codex_token"`, `name="api_key"`, `Authorize and copy`, `href="/help/agent">Agent API guide</a>`}},
		{"personalSettings", view{User: user, PersonalTab: "settings", Data: settingsView{aiStatus: aiStatus{AIKind: string(anthropicKey), AIProfile: "off", Model: "claude-opus-5-5", ModelOptions: ai.AnthropicModels}}},
			[]string{`CAVE(1)`, `Your Anthropic API key is set`, `name="anthropic_key"`, `action="/personal/anthropic-key/remove"`, `action="/personal/ai-model"`, `<option value="claude-opus-5-5" selected>`, `claude-sonnet-5-5 (default)`}},
		{"personal", view{User: user, PersonalTab: "page", Data: personalView{Previewing: true, editorView: editorView{Page: store.Page{ID: "mine", Kind: "personal"}, Surface: homeEditor, Active: store.Thread{ID: "thread"}, aiStatus: aiStatus{AIKind: string(anthropicKey)},
			Usage: store.ThreadUsage{Calls: 2, LastInput: 3020, LastCached: 3000, Input: 6032, Output: 20, TranscriptBytes: 1400}}}}, []string{`CAVE(1)`, `data-transcript-bytes="1400"`, `data-usage="2 3000 -"`, `Your Anthropic API key`, `x-text="usageLine"`}},
		{"forum", view{User: user, Data: forumView{Page: forum, Workspace: boardView{Editing: true, Editor: editorView{Page: forum, Surface: boardEditor, Active: store.Thread{ID: "thread"}, Draft: store.Draft{BaseID: "base-id", HeadID: "head-id"}, PreviewSite: "https://preview.example", Messages: []store.Message{{Role: "user", Content: "<script>alert(1)</script>"}}}}}}, []string{`CAVE(1)`, `src="/static/editor.js"`, `x-data="caveEditor"`, `action="/shared/forum/threads/thread/run"`, `data-page-forum="/forum/discussions"`, `name="base_id" value="base-id"`, `name="head_id" value="head-id" :value="head"`, `&lt;script&gt;`}},
		{"proposals", view{User: user, Data: proposalsView{Page: page, PagePath: "/shared/hacker-house", Proposals: []store.Proposal{{ID: "pinned", CandidateID: "candidate", Status: "pending"}}}}, []string{
			`CAVE(1)`, `/pages/page/proposals/pinned`, `candidate`, `pending`,
			`<a class="auth-back" href="/shared/hacker-house"><span aria-hidden="true">← </span>Back to Hacker House</a>` + "\n  <h1>Page proposals</h1>",
		}},
		{"review", view{User: user, Data: reviewView{Page: page, Proposal: store.Proposal{PageID: "page", ID: "pinned", CandidateID: "candidate", Status: "pending"}, Diff: `+ <script>alert(1)</script>`, Stale: true, PreviewURL: "https://preview.example/candidate", ReviewURL: "/pages/page/proposals/pinned", BackURL: "/pages/page/proposals", Admin: true}}, []string{
			`CAVE(1)`, `&lt;script&gt;`, `src="https://preview.example/candidate"`, `value="approve" disabled`, `value="reject"`,
			`<a class="auth-back" href="/pages/page/proposals"><span aria-hidden="true">← </span>Back to proposals</a>` + "\n  " + `<p class="kicker">Admin review`,
		}},
		{"review", view{Data: reviewView{Page: page, Proposal: store.Proposal{PageID: "page", ID: "pinned", CandidateID: "candidate", Status: "pending", Author: store.Profile{ID: "author", Alias: "<b>Ann</b>"}}, ReviewURL: "/pages/page/proposals/pinned"}}, []string{`CAVE(1)`, `Waiting for an admin`, `&lt;b&gt;Ann&lt;/b&gt;`}},
		{"admin", view{User: store.User{ID: "root", Approved: true, RootAdmin: true}, Data: adminView{Shared: &SharedAI{Name: "DeepSeek", Models: []ai.Model{{ID: "deepseek-v4-pro"}, {ID: "deepseek-flash"}}}, SharedModel: "deepseek-flash",
			Members: []store.MemberUsage{{Profile: store.Profile{ID: "m1", Alias: "<b>Ana</b>"}, Email: "ana@example.test", SharedAI: true, SharedInput: 12345, SharedOutput: 678, Input: 2_500_000, Output: 900}}}},
			[]string{`CAVE(1)`, `DeepSeek`, `<option value="deepseek-v4-pro">deepseek-v4-pro (default)</option>`, `<option value="deepseek-flash" selected>`, `action="/admin/shared-model"`, `&lt;b&gt;Ana&lt;/b&gt;`, `12.3K / 0.7K`, `2.5M / 0.9K`, `action="/admin/shared/m1"`, `value="revoke"`, `href="/admin/entry"`}},
		{"accountSettings", view{User: user, PersonalTab: "account"}, []string{`CAVE(1)`, `class="brand-mark"`, `href="/personal/settings" aria-current="page"`, `name="alias"`}},
		{"proposals", view{User: user, Data: proposalsView{Page: forum}}, []string{`CAVE(1)`, `href="/static/entry.css"`}},
		{"review", view{User: user, Data: reviewView{Page: forum}}, []string{`CAVE(1)`, `href="/static/entry.css"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			tt.v.Screen = tt.name // Match the production renderer.
			if err := templates.ExecuteTemplate(&buf, tt.name, tt.v); err != nil {
				t.Fatal(err)
			}
			body := buf.String()
			wantManual := false
			for _, want := range tt.want {
				if want == `CAVE(1)` {
					wantManual = true
				}
			}
			if strings.Contains(body, `class="manual-page"`) != wantManual || strings.Contains(body, `href="/static/entry.css"`) != wantManual {
				t.Errorf("expected manual theme and stylesheet: %t", wantManual)
			}
			brand := "Cave"
			if wantManual {
				brand = "CAVE(1)"
			}
			if strings.Count(body, `<span class="brand-mark" aria-hidden="true"></span>`+brand+`</a>`) != 1 {
				t.Errorf("expected one Cave arch immediately before %s", brand)
			}
			for _, want := range tt.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, forbidden := range []string{"allow-same-origin", "#ZgotmplZ", "<script>alert(1)</script>", "<img src=x onerror"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("unexpected %q", forbidden)
				}
			}
		})
	}
}

func TestTrustedHeadersAndVendorArtifact(t *testing.T) {
	h := New(nil, Config{AppURL: "http://localhost:8080", PreviewURL: "http://127.0.0.1:8081"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("shell: %d %v", w.Code, w.Header())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src http://127.0.0.1:8081") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-") {
		t.Fatalf("wrong CSP: %q", csp)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src 'self';") || !strings.Contains(w.Body.String(), `href="/static/entry.css"`) {
		t.Fatal("landing page must allow and load its local design assets")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/cave.webp", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("cover image: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/vendor/alpine-csp-3.17.5.min.js", nil))
	digest := sha256.Sum256(w.Body.Bytes())
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") || hex.EncodeToString(digest[:]) != "48c170c92032e527cbae71b8ce75cf1f96ca06fa869a6120ef0fe438d8e92c36" {
		t.Fatalf("vendored asset: %d %v sha256:%x", w.Code, w.Header(), digest)
	}
}

func TestProjectContactValidation(t *testing.T) {
	for _, good := range []string{"https://team.example/contact?src=board", "http://team.example", "mailto:person@example.com"} {
		if !postboard.ValidContact(good) {
			t.Errorf("rejected %q", good)
		}
	}
	for _, bad := range []string{"", "/local", "//external.example", "javascript:alert(1)", "data:text/html,hi", "https:external.example", "https://trusted.example@elsewhere.example", `https:\\example.test`, "mailto:person@example.com?bcc=x"} {
		if postboard.ValidContact(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

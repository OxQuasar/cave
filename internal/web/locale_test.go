package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestUILanguagePreference(t *testing.T) {
	h := New(nil, Config{AppURL: "http://localhost:8080"})
	get := func(path, accept string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept-Language", accept)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	for _, tt := range []struct {
		accept, language string
	}{
		{"", "en"},
		{"fr-FR", "en"},
		{"en-US;q=0.8,zh-TW;q=0.9", "zh-CN"},
		{"zh-CN;q=0.3,en;q=0.8", "en"},
	} {
		w := get("/login", tt.accept, nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Language") != tt.language || !strings.Contains(w.Body.String(), `<html lang="`+tt.language+`" class="manual-page">`) {
			t.Errorf("Accept-Language %q: status %d, content-language %q", tt.accept, w.Code, w.Header().Get("Content-Language"))
		}
	}

	selected := get("/login?lang=zh", "en", nil)
	cookies := selected.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != languageCookie || cookies[0].Path != "/" || cookies[0].MaxAge <= 0 || !cookies[0].HttpOnly {
		t.Fatalf("expected a persistent language preference; got %v", cookies)
	}
	saved := get("/login", "en", cookies[0])
	if saved.Header().Get("Content-Language") != "zh-CN" || !strings.Contains(saved.Body.String(), "电子邮箱") {
		t.Fatal("saved Chinese preference did not survive navigation")
	}
	reversed := get("/login?lang=en", "zh", cookies[0])
	if reversed.Header().Get("Content-Language") != "en" || !strings.Contains(reversed.Body.String(), "Email address") {
		t.Fatal("switching to English should override earlier Chinese preference")
	}
}

func TestSwitchLanguagePreservesPageState(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/personal?thread=t1&notice=applied&lang=en", nil)
	_, target := languageLinks(r, view{Screen: "personal"})
	link, err := url.Parse(target)
	if err != nil || link.Path != "" || link.Host != "" || link.Query().Get("thread") != "t1" || link.Query().Get("notice") != "applied" || link.Query().Get("lang") != "zh-CN" {
		t.Fatalf("wrong language switch target %q", target)
	}

	r = httptest.NewRequest(http.MethodPost, "/signup", nil)
	_, target = languageLinks(r, view{Screen: "loginSent", Back: "/signup/sent?next=post"})
	if target != "/signup/sent?lang=zh-CN&next=post" {
		t.Fatalf("post-signup language switch target %q", target)
	}
}

func TestChineseConfirmationAndInvalidLogin(t *testing.T) {
	h := New(nil, Config{AppURL: "http://localhost:8080"})
	token, _, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	token += "." + tokenEncoding.EncodeToString([]byte("recipient@example.com"))
	path := "/login/confirm?token=" + token + "&lang=zh-CN"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK || w.Header().Get("Referrer-Policy") != "strict-origin" || !strings.Contains(w.Body.String(), "验证邮箱") || !strings.Contains(w.Body.String(), `name="token" value="`+token+`"`) {
		t.Fatalf("language switch did not preserve the confirmation form; status %d", w.Code)
	}

	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("email=bad"))
	r.Header.Set("Accept-Language", "zh-CN")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://localhost:8080")
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "请输入有效的邮箱地址。") {
		t.Fatalf("invalid email: expected a Chinese validation error, got %d", w.Code)
	}
}

func TestLoginContinuation(t *testing.T) {
	h := New(nil, Config{AppURL: "http://localhost:8080"})
	for key, destination := range map[string]string{
		"post":                          "/shared/hacker-house",
		"projects:club":                 "/shared/club",
		"chat":                          "/personal?view=draft#chat-heading",
		"links":                         "/personal/links#homepage-links",
		"settings":                      "/personal/ai-settings",
		"agent":                         "/personal/ai-settings#local-agent-heading",
		"forum":                         "/forum",
		"community:hacker-house":        "/shared/hacker-house/join",
		"community:forum":               "/personal",
		"community://elsewhere.example": "/personal",
		"community:../personal":         "/personal",
		"https://elsewhere.example":     "/personal",
		"//elsewhere.example":           "/personal",
		"/logout":                       "/personal",
	} {
		expected := key
		if destination == personalPath {
			expected = ""
		}
		target := "/login?next=" + url.QueryEscape(key)
		r := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `name="next" value="`+key+`"`) != (expected != "") {
			t.Errorf("%q was not filtered on the sign-in form", key)
		}
		post := httptest.NewRequest(http.MethodPost, "/login/confirm?next=post", strings.NewReader(url.Values{"next": {key}}.Encode()))
		post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if err := post.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if got := loginDestination(loginNext(post)); got != destination {
			t.Errorf("after sign-in: %q -> %q, want %q", key, got, destination)
		}
	}
}
